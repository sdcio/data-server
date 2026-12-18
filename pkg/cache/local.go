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
	"fmt"
	"slices"

	"github.com/sdcio/cache/pkg/cache"
	"github.com/sdcio/cache/pkg/config"
	"github.com/sdcio/cache/pkg/store/filesystem"
	"github.com/sdcio/cache/pkg/types"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer"
	treeproto "github.com/sdcio/data-server/pkg/tree/importer/proto"
	"github.com/sdcio/sdc-protos/tree_persist"
	"google.golang.org/protobuf/proto"
)

func NewLocalCache(cfg *config.CacheConfig) (Client, error) {

	fnc, err := filesystem.PreConfigureFilesystemInitFunc(cfg.Dir)
	if err != nil {
		return nil, err
	}

	cache, err := cache.NewCache(fnc)
	if err != nil {
		return nil, err
	}

	return &LocalCache{
		Cache: cache,
	}, nil
}

type LocalCache struct {
	*cache.Cache
}

// decodeIntent unmarshals stored bytes into an IntentAdapter.
// Running reads use the same bytes and narrow the result to ImportConfigAdapter.
func (l *LocalCache) decodeIntent(b []byte) (importer.IntentAdapter, error) {
	result := &tree_persist.Intent{}
	if err := proto.Unmarshal(b, result); err != nil {
		return nil, err
	}
	return treeproto.NewProtoTreeImporter(result), nil
}

func (l *LocalCache) InstanceIntentGet(ctx context.Context, cacheName string, intentName string) (importer.IntentAdapter, error) {
	if intentName == consts.RunningIntentName {
		return nil, fmt.Errorf("intent %q is not accessible via InstanceIntentGet; use InstanceRunningGet", intentName)
	}
	b, err := l.Cache.InstanceIntentGet(ctx, cacheName, intentName)
	if err != nil {
		return nil, err
	}
	return l.decodeIntent(b)
}

func (l *LocalCache) InstanceIntentsList(ctx context.Context, cacheName string) ([]string, error) {
	names, err := l.Cache.InstanceIntentsList(ctx, cacheName)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(names))
	for _, n := range names {
		if n != consts.RunningIntentName {
			result = append(result, n)
		}
	}
	return result, nil
}

func (l *LocalCache) InstanceIntentGetAll(ctx context.Context, cacheName string, excludeIntentNames []string, intentChanOrig chan<- importer.IntentAdapter, errChanOrig chan<- error) {
	var streamErr error
	defer func() {
		finishIntentStream(ctx, streamErr, intentChanOrig, errChanOrig)
	}()

	// Cancel before finishIntentStream so the store stream releases before any errChanOrig wait.
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	exclude := excludeIntentNames
	if !slices.Contains(exclude, consts.RunningIntentName) {
		exclude = append(slices.Clone(exclude), consts.RunningIntentName)
	}

	intentChan := make(chan *types.Intent, 5)
	errChan := make(chan error, 1)

	go l.Cache.InstanceIntentGetAll(streamCtx, cacheName, exclude, intentChan, errChan)

	for intent := range intentChan {
		adapter, err := l.decodeIntent(intent.Data())
		if err != nil {
			streamErr = err
			return
		}
		select {
		case intentChanOrig <- adapter:
		case <-ctx.Done():
			streamErr = ctx.Err()
			return
		}
	}
	streamErr = <-errChan
}

func finishIntentStream(ctx context.Context, err error, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
	defer close(intentChan)
	defer close(errChan)
	if err == nil {
		return
	}
	// Buffered or waiting errChan receives err even when ctx is already done.
	select {
	case errChan <- err:
		return
	default:
	}
	select {
	case errChan <- err:
	case <-ctx.Done():
	}
}

func (l *LocalCache) InstanceIntentModify(ctx context.Context, cacheName string, intent *tree_persist.Intent) error {
	b, err := proto.Marshal(intent)
	if err != nil {
		return err
	}
	return l.Cache.InstanceIntentModify(ctx, cacheName, intent.GetIntentName(), b)
}

// InstanceRunningGet loads "running" from the disk store under the running intent name.
func (l *LocalCache) InstanceRunningGet(ctx context.Context, cacheName string) (importer.ImportConfigAdapter, error) {
	b, err := l.Cache.InstanceIntentGet(ctx, cacheName, consts.RunningIntentName)
	if err != nil {
		return nil, err
	}
	return l.decodeIntent(b)
}

// InstanceRunningModify stores "running" on disk under the running intent name.
func (l *LocalCache) InstanceRunningModify(ctx context.Context, cacheName string, intent *tree_persist.Intent) error {
	b, err := proto.Marshal(intent)
	if err != nil {
		return err
	}
	return l.Cache.InstanceIntentModify(ctx, cacheName, consts.RunningIntentName, b)
}
