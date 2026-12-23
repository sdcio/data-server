// Copyright 2024 Nokia
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sdcio/data-server/pkg/cache/configserver"
	"github.com/sdcio/data-server/pkg/cache/configsnapshot"
	"github.com/sdcio/data-server/pkg/tree/importer"
	"github.com/sdcio/sdc-protos/tree_persist"
)

// ConfigServerCache is the Cache.Type: config-server Client: real Intents
// are read through and written to a configserver.ConfigSnapshotClient port over
// the colocated config-server controller (ConfigSnapshotService) — this
// backend never persists its own copy of them, and Modify/Delete write
// through synchronously at apply time, the same moment Cache.Type: local
// persists last-applied, so last-applied never lags behind southbound apply
// (see pkg/cache/docs/adr/0003-config-server-write-path-real-last-applied-writes.md).
// "running" never reaches this backend's port; InstanceRunningModify is a no-op
// write after an existence check (see RunningPersister).
type ConfigServerCache struct {
	client configserver.ConfigSnapshotClient

	mu        sync.RWMutex
	instances map[string]struct{}
}

// NewConfigServerCache returns a Client backed by client for real Intents.
// Every InstanceIntent* call derives its target namespace/name from the
// cacheInstanceName it's given (see target), so a single ConfigServerCache
// correctly serves datastores across multiple Kubernetes namespaces.
// ConfigServerCache satisfies IntentWriter directly (Modify/Delete write
// through the ConfigSnapshotClient port to config-server).
func NewConfigServerCache(client configserver.ConfigSnapshotClient) *ConfigServerCache {
	return &ConfigServerCache{
		client:    client,
		instances: map[string]struct{}{},
	}
}

// target derives the target namespace/name from cacheInstanceName, mirroring
// config-server's own <target namespace>.<target name> datastore-naming
// convention. It returns ErrMalformedDatastoreName when cacheInstanceName
// doesn't decode into a non-empty namespace and a non-empty name.
func (c *ConfigServerCache) target(cacheInstanceName string) (configserver.Target, error) {
	return splitDatastoreName(cacheInstanceName)
}

// InstanceCreate/InstanceDelete/InstanceClose/InstanceExists/InstancesList
// track instance existence only: real intents live in config-server, never
// locally, so there is no per-instance data to create or delete.

// InstanceCreate/InstanceDelete error on an already-existing/missing
// instance, mirroring the error semantics of the underlying
// github.com/sdcio/cache Cache.InstanceCreate/InstanceDelete that LocalCache
// itself defers to for the same methods.
func (c *ConfigServerCache) InstanceCreate(ctx context.Context, cacheInstanceName string) error {
	if _, err := c.target(cacheInstanceName); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.instances[cacheInstanceName]; exists {
		return fmt.Errorf("configserver cache: instance %q already exists", cacheInstanceName)
	}
	c.instances[cacheInstanceName] = struct{}{}
	return nil
}

func (c *ConfigServerCache) InstanceDelete(ctx context.Context, cacheInstanceName string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.instances[cacheInstanceName]; !exists {
		return fmt.Errorf("configserver cache: instance %q does not exist", cacheInstanceName)
	}
	delete(c.instances, cacheInstanceName)
	return nil
}

// InstanceClose removes the instance's running entry same as InstanceDelete:
// github.com/sdcio/cache's own Cache.InstanceClose (which LocalCache defers
// to) does the same — it closes the instance's store handle and then
// deletes it from the instance map, the same end state InstanceDelete
// reaches directly. There is no lighter-weight "close but keep" state to
// preserve here, since this backend's only local state for an instance is
// the running store itself.
func (c *ConfigServerCache) InstanceClose(ctx context.Context, cacheInstanceName string) error {
	return c.InstanceDelete(ctx, cacheInstanceName)
}

func (c *ConfigServerCache) InstanceExists(ctx context.Context, cacheInstanceName string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, exists := c.instances[cacheInstanceName]
	return exists
}

func (c *ConfigServerCache) InstancesList(ctx context.Context) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := make([]string, 0, len(c.instances))
	for name := range c.instances {
		result = append(result, name)
	}
	return result
}

// InstanceIntentsList calls List, mapped down to names only — client.List
// always returns full objects on the config-server side, so there is no
// cheaper name-only mode to prefer.
func (c *ConfigServerCache) InstanceIntentsList(ctx context.Context, cacheInstanceName string) ([]string, error) {
	target, err := c.target(cacheInstanceName)
	if err != nil {
		return nil, err
	}
	docs, err := c.client.List(ctx, target)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(docs))
	for _, d := range docs {
		names = append(names, d.IntentName())
	}
	return names, nil
}

// InstanceIntentGet calls Get, wrapping the result in an
// importer.IntentAdapter per the ADR's field-mapping table.
func (c *ConfigServerCache) InstanceIntentGet(ctx context.Context, cacheName string, intentName string) (importer.IntentAdapter, error) {
	target, err := c.target(cacheName)
	if err != nil {
		return nil, err
	}
	doc, err := c.client.Get(ctx, target, lookupConfigName(target, intentName))
	if err != nil {
		return nil, err
	}
	return configsnapshot.NewImportAdapter(doc)
}

// InstanceIntentExists calls Get and maps "not found" to (false, nil),
// matching the Client contract's existing meaning of that return; any other
// error propagates as (false, err).
func (c *ConfigServerCache) InstanceIntentExists(ctx context.Context, cacheName string, intentName string) (bool, error) {
	target, err := c.target(cacheName)
	if err != nil {
		return false, err
	}
	_, err = c.client.Get(ctx, target, lookupConfigName(target, intentName))
	if err != nil {
		if errors.Is(err, configserver.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// InstanceIntentGetAll calls List, then ranges over the results sending each
// into intentChan, closing intentChan/errChan when done or on ctx.Done() —
// mirroring LocalCache.InstanceIntentGetAll's existing shape.
//
// excludeIntentNames is accepted for interface compatibility but is always a
// no-op in practice: config-server has no "running" Config resource, so it
// can never appear in a List result to begin with.
func (c *ConfigServerCache) InstanceIntentGetAll(ctx context.Context, cacheName string, excludeIntentNames []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
	var streamErr error
	defer func() {
		finishIntentStream(ctx, streamErr, intentChan, errChan)
	}()

	target, err := c.target(cacheName)
	if err != nil {
		streamErr = err
		return
	}

	docs, err := c.client.List(ctx, target)
	if err != nil {
		streamErr = err
		return
	}

	for _, d := range docs {
		adapter, err := configsnapshot.NewImportAdapter(d)
		if err != nil {
			streamErr = err
			return
		}
		select {
		case <-ctx.Done():
			streamErr = ctx.Err()
			return
		case intentChan <- adapter:
		}
	}
}

// InstanceRunningModify validates the instance exists and discards the
// payload: running is not stored under this backend, and nothing reads it.
func (c *ConfigServerCache) InstanceRunningModify(ctx context.Context, cacheName string, intent *tree_persist.Intent) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if _, exists := c.instances[cacheName]; !exists {
		return fmt.Errorf("configserver cache: instance %q does not exist", cacheName)
	}
	return nil
}

// InstanceIntentModify flattens intent into a Document (see
// configsnapshot.DocumentFromIntent) and writes it through the port
// synchronously, at the same moment TransactionSet's apply loop calls it —
// matching Cache.Type: local's write-at-apply timing so last-applied never
// lags behind southbound apply.
func (c *ConfigServerCache) InstanceIntentModify(ctx context.Context, cacheName string, intent *tree_persist.Intent) error {
	target, err := c.target(cacheName)
	if err != nil {
		return err
	}
	name := lookupConfigName(target, intent.GetIntentName())
	doc, err := configsnapshot.DocumentFromIntent(target, name, intent)
	if err != nil {
		return err
	}
	return c.client.Modify(ctx, target, doc)
}

// InstanceIntentDelete writes through the port's Delete synchronously.
// When ignoreNonExisting is false, it verifies the intent exists first so
// missing intents return ErrNotFound (matching LocalCache).
func (c *ConfigServerCache) InstanceIntentDelete(ctx context.Context, cacheName string, intentName string, ignoreNonExisting bool) error {
	target, err := c.target(cacheName)
	if err != nil {
		return err
	}
	name := lookupConfigName(target, intentName)
	if !ignoreNonExisting {
		if _, err := c.client.Get(ctx, target, name); err != nil {
			return err
		}
	}
	return c.client.Delete(ctx, target, name)
}

var (
	_ IntentReader      = (*ConfigServerCache)(nil)
	_ IntentWriter      = (*ConfigServerCache)(nil)
	_ RunningPersister  = (*ConfigServerCache)(nil)
	_ InstanceLifecycle = (*ConfigServerCache)(nil)
	_ Client            = (*ConfigServerCache)(nil)
)
