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

package scrapligo

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/beevik/etree"
	scraplinetconf "github.com/scrapli/scrapligo/driver/netconf"
	"github.com/scrapli/scrapligo/driver/options"
	"github.com/scrapli/scrapligo/response"
	"github.com/scrapli/scrapligo/util"

	"github.com/sdcio/data-server/pkg/config"
	"github.com/sdcio/data-server/pkg/datastore/target/netconf/types"
)

// normalizeTransportError translates scrapligo's own opaque connection-drop
// sentinel (util.ErrConnectionError) into io.EOF.
//
// scrapligo's channel read loop swallows a real transport io.EOF/connection
// drop and re-surfaces it as util.ErrConnectionError (see
// scrapligo/channel/read.go and driver/netconf/rpc.go), so callers that only
// understand the standard io/net error vocabulary would otherwise never
// recognize a mid-flight transport drop. This keeps that scrapligo-specific
// knowledge contained to this driver adapter, per the Driver interface
// abstraction: everything on the other side of the Driver interface (nc.go)
// stays driver-agnostic and only needs to know about io.EOF/net.Error.
func normalizeTransportError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, util.ErrConnectionError) {
		return fmt.Errorf("%w: %w", io.EOF, err)
	}
	// A peer that vanished without FIN/RST only surfaces as an RPC timeout.
	if errors.Is(err, util.ErrTimeoutError) {
		return fmt.Errorf("%w: %w", os.ErrDeadlineExceeded, err)
	}
	return err
}

// parseReply parses the rpc-reply and fails on any rpc-error that is not a
// warning, the same way for every RPC.
//
// The decision is made on the parsed reply rather than on scrapligo's
// classification: resp.Failed is also set for warning-only replies and for an
// rpc-error element inside <data>, and resp.ErrorMessages misses
// namespace-prefixed elements and tags split by NETCONF 1.1 chunk markers.
func parseReply(resp *response.NetconfResponse) (*etree.Document, error) {
	doc, failing, err := parseReplyElements(resp)
	if err != nil {
		return nil, err
	}
	if len(failing) > 0 {
		return nil, replyError(resp, failing)
	}
	return doc, nil
}

func parseReplyElements(resp *response.NetconfResponse) (*etree.Document, []*etree.Element, error) {
	doc := etree.NewDocument()
	if err := doc.ReadFromString(resp.Result); err != nil {
		if resp.Failed != nil {
			return nil, nil, resp.Failed
		}
		return nil, nil, err
	}
	var failing []*etree.Element
	for _, e := range replyRPCErrors(doc) {
		if childText(e, "error-severity") != "warning" {
			failing = append(failing, e)
		}
	}
	// scrapligo flagged a failure that no rpc-error in the reply explains, e.g. 1.1 framing
	if resp.Failed != nil && len(doc.FindElements("//rpc-error")) == 0 {
		return nil, nil, resp.Failed
	}
	return doc, failing, nil
}

// replyRPCErrors returns the reply's rpc-errors at any depth, since some
// devices nest them (Junos <commit-results>), but not inside the reply's
// <data>: that is device content returned by get, get-config, and get-data.
func replyRPCErrors(doc *etree.Document) []*etree.Element {
	root := doc.Root()
	if root == nil {
		return nil
	}
	var errs []*etree.Element
	for _, c := range root.ChildElements() {
		switch c.Tag {
		case "data":
			// device content, never an rpc-error of this reply
		case "rpc-error":
			errs = append(errs, c)
		default:
			errs = append(errs, c.FindElements(".//rpc-error")...)
		}
	}
	return errs
}

// rpcErrorReply is a reply failing with rpc-errors. Its message is the failing
// rpc-errors only: scrapligo's error quotes the request and the reply, whose
// message-id changes with every RPC, so the same rejection would read
// differently on every attempt. cause, scrapligo's error, stays reachable
// through errors.Is and errors.As.
type rpcErrorReply struct {
	rpcErrors string
	cause     error
}

func (e *rpcErrorReply) Error() string { return "rpc-reply with errors: " + e.rpcErrors }

func (e *rpcErrorReply) Unwrap() error { return e.cause }

// replyError returns an rpcErrorReply for the failing rpc-errors, wrapped with
// types.ErrCapabilitiesChanged when one of them is a capabilities-changed
// rejection.
func replyError(resp *response.NetconfResponse, failing []*etree.Element) error {
	var sb strings.Builder
	for _, e := range failing {
		e.WriteTo(&sb, &etree.WriteSettings{})
	}
	var err error = &rpcErrorReply{rpcErrors: sb.String(), cause: resp.Failed}
	for _, e := range failing {
		if childText(e, "error-severity") == "error" &&
			childText(e, "error-tag") == "resource-denied" &&
			childText(e, "error-app-tag") == "capabilities-changed" {
			return fmt.Errorf("%w: %w", types.ErrCapabilitiesChanged, err)
		}
	}
	return err
}

// childText matches tag in any namespace prefix.
func childText(e *etree.Element, tag string) string {
	if c := e.SelectElement(tag); c != nil {
		return strings.TrimSpace(c.Text())
	}
	return ""
}

// closeTimeout bounds how long Close waits for scrapligo's graceful shutdown.
const closeTimeout = 3 * time.Second

// ScrapligoNetconfTarget is a single NETCONF session. It is safe for
// concurrent use: RPCs are serialized because scrapligo's driver assigns
// message-ids and writes frames without synchronization.
type ScrapligoNetconfTarget struct {
	driver *scraplinetconf.Driver
	// rpcMu serializes RPCs on the session; Close does not take it so it can
	// interrupt an RPC blocked on a dead peer.
	rpcMu sync.Mutex
	// scrapligo's Driver.Close blocks forever when called a second time
	closeOnce sync.Once
	closeErr  error
}

// NewScrapligoNetconfTarget inits a new ScrapligoNetconfTarget which is already connected to the target node
func NewScrapligoNetconfTarget(cfg *config.SBI) (*ScrapligoNetconfTarget, error) {
	opts := []util.Option{
		options.WithAuthNoStrictKey(),
		options.WithNetconfForceSelfClosingTags(),
		options.WithTransportType("standard"),
		options.WithPort(int(cfg.Port)),
		options.WithTimeoutOps(cfg.Timeout),
	}

	if cfg.Credentials != nil {
		opts = append(opts,
			options.WithAuthUsername(cfg.Credentials.Username),
			options.WithAuthPassword(cfg.Credentials.Password),
		)
	}
	if cfg.NetconfOptions.PreferredNCVersion != "" {
		opts = append(opts,
			options.WithNetconfPreferredVersion(cfg.NetconfOptions.PreferredNCVersion),
		)
	}
	// init the netconf driver
	d, err := scraplinetconf.NewDriver(cfg.Address, opts...)
	if err != nil {
		return nil, err
	}

	err = d.Open()
	if err != nil {
		return nil, err
	}

	return &ScrapligoNetconfTarget{
		driver: d,
	}, nil
}

// Close shuts the session down and always returns within closeTimeout.
//
// scrapligo's graceful Close blocks forever once the transport is dead, so
// after the timeout the underlying transport is closed directly and the
// abandoned graceful close is left to finish in the background.
func (snt *ScrapligoNetconfTarget) Close() error {
	if snt == nil {
		return nil
	}
	if snt.driver == nil {
		return nil
	}
	snt.closeOnce.Do(func() {
		done := make(chan error, 1)
		go func() { done <- snt.driver.Close() }()

		select {
		case err := <-done:
			snt.closeErr = err
		case <-time.After(closeTimeout):
			if snt.driver.Transport != nil {
				_ = snt.driver.Transport.Close(true)
			}
			snt.closeErr = fmt.Errorf("closing netconf session: %w", os.ErrDeadlineExceeded)
		}
	})
	return snt.closeErr
}

// rpc runs a single scrapligo RPC while holding the session's RPC lock.
func (snt *ScrapligoNetconfTarget) rpc(call func() (*response.NetconfResponse, error)) (*response.NetconfResponse, error) {
	snt.rpcMu.Lock()
	defer snt.rpcMu.Unlock()
	return call()
}

func (snt *ScrapligoNetconfTarget) IsAlive() bool {
	if snt == nil || snt.driver == nil {
		return false
	}
	if snt.driver.Transport == nil {
		return false
	}
	return snt.driver.Transport.IsAlive()
}

// EditConfig transforms the generalized EditConfig into the scrapligo implementation
func (snt *ScrapligoNetconfTarget) EditConfig(target string, config string) (*types.NetconfResponse, error) {
	// add the <config/> tag to the provided config data
	xdoc := fmt.Sprintf("<config>%s</config>", config)

	// send the edit config rpc
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.EditConfig(target, xdoc)
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, err := parseReply(resp)
	if err != nil {
		return nil, err
	}
	return types.NewNetconfResponse(x), nil
}

func (snt *ScrapligoNetconfTarget) GetConfig(source string, filter string) (*types.NetconfResponse, error) {
	// prepare the filter to hand it to scrapli
	filterDoc := createFilterOption(filter)

	// execute the GetConfig rpc
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.GetConfig(source, filterDoc, options.WithNetconfForceSelfClosingTags())
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, err := parseReply(resp)
	if err != nil {
		return nil, err
	}

	// the actual config is contained under /rpc-reply/data/ in the result document.
	// so we are extracting that portion
	newRootXpath := "/rpc-reply/data"
	r := x.FindElement(newRootXpath)
	if r == nil {
		return nil, fmt.Errorf("unable to find %q in %s", newRootXpath, resp.Result)
	}

	// making the new retrieved path the new root element of the xml doc
	x.SetRoot(r)

	// return the rpc result
	return types.NewNetconfResponse(x), nil
}

func (snt *ScrapligoNetconfTarget) Commit() (*types.NetconfResponse, error) {
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.Commit()
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, err := parseReply(resp)
	if err != nil {
		return nil, err
	}
	return types.NewNetconfResponse(x), nil
}

func (snt *ScrapligoNetconfTarget) Discard() error {
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.Discard()
	})
	if err != nil {
		return normalizeTransportError(err)
	}
	_, err = parseReply(resp)
	return err
}

func (snt *ScrapligoNetconfTarget) Get(filter string) (*types.NetconfResponse, error) {
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.Get(filter)
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, err := parseReply(resp)
	if err != nil {
		return nil, err
	}

	newRootXpath := "/rpc-reply/data"
	r := x.FindElement(newRootXpath)
	if r == nil {
		return nil, fmt.Errorf("unable to find %q in %s", newRootXpath, resp.Result)
	}

	x.SetRoot(r)

	return types.NewNetconfResponse(x), nil
}

func (snt *ScrapligoNetconfTarget) Lock(target string) (*types.NetconfResponse, error) {
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.Lock(target)
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, failing, err := parseReplyElements(resp)
	if err != nil {
		return nil, err
	}
	if len(failing) > 0 {
		err := replyError(resp, failing)
		if errors.Is(err, types.ErrCapabilitiesChanged) {
			return nil, err
		}
		if owner, ok := lockOwner(failing); ok {
			if own := snt.driver.SessionID(); own != 0 && owner == strconv.FormatUint(own, 10) {
				return nil, fmt.Errorf("%w: %w", types.ErrLockHeldBySelf, err)
			}
			return nil, fmt.Errorf("%w: %w", types.ErrLockHeld, err)
		}
		return nil, err
	}

	return types.NewNetconfResponse(x), nil
}

// lockOwner returns the error-info/session-id of the first failing rpc-error
// that names a lock owner.
func lockOwner(failing []*etree.Element) (string, bool) {
	for _, e := range failing {
		if info := e.SelectElement("error-info"); info != nil {
			if id := childText(info, "session-id"); id != "" {
				return id, true
			}
		}
	}
	return "", false
}

func (snt *ScrapligoNetconfTarget) Unlock(target string) (*types.NetconfResponse, error) {
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.Unlock(target)
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, err := parseReply(resp)
	if err != nil {
		return nil, err
	}

	return types.NewNetconfResponse(x), nil
}

func (snt *ScrapligoNetconfTarget) Validate(source string) (*types.NetconfResponse, error) {
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.Validate(source)
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, err := parseReply(resp)
	if err != nil {
		return nil, err
	}

	return types.NewNetconfResponse(x), nil
}

func (snt *ScrapligoNetconfTarget) CopyConfig(source, target string) (*types.NetconfResponse, error) {
	resp, err := snt.rpc(func() (*response.NetconfResponse, error) {
		return snt.driver.CopyConfig(source, target)
	})
	if err != nil {
		return nil, normalizeTransportError(err)
	}
	x, err := parseReply(resp)
	if err != nil {
		return nil, err
	}

	return types.NewNetconfResponse(x), nil
}

// createFilterOption is a helper function that populates the Filter field for the internal Scrapligo RPC instantiation
func createFilterOption(filter string) util.Option {
	return func(x interface{}) error {
		oo, ok := x.(*scraplinetconf.OperationOptions)

		if !ok {
			return util.ErrIgnoredOption
		}
		oo.Filter = filter
		return nil
	}
}
