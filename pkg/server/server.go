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

package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware"
	grpc_prometheus "github.com/grpc-ecosystem/go-grpc-prometheus"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	logf "github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	_ "google.golang.org/grpc/encoding/gzip" // Install the gzip compressor
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	"github.com/sdcio/data-server/pkg/cache"
	"github.com/sdcio/data-server/pkg/config"
	"github.com/sdcio/data-server/pkg/datastore"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/schema"
)

type Server struct {
	config *config.Config
	ready  bool

	ctx context.Context
	cfn context.CancelFunc

	srv *grpc.Server
	sdcpb.UnimplementedDataServerServer
	sdcpb.UnimplementedSchemaServerServer

	router *mux.Router
	reg    *prometheus.Registry

	datastores *DatastoreMap

	schemaClient schema.Client
	// schemaRegistry pools schema-bound instances across datastores that
	// share the same schema identity (name, vendor, version). It is
	// constructed once schemaClient is known, see createSchemaClient.
	schemaRegistry *schemaClient.Registry
	cacheClient    cache.Client
	cacheConn      *grpc.ClientConn

	gnmiOpts []grpc.DialOption
}

var errUnknownDatastore = errors.New("unknown datastore")

// DatastoreMap indexes active datastores by name.
// md guards short map lookups and mutations; pending serializes add and delete
// lifecycle operations per name so slow Stop/Delete I/O runs without holding md.
type DatastoreMap struct {
	md         *sync.RWMutex
	datastores map[string]*datastore.Datastore
	pending    map[string]chan struct{}
}

func NewDatastoreMap() *DatastoreMap {
	return &DatastoreMap{
		md:         &sync.RWMutex{},
		datastores: map[string]*datastore.Datastore{},
		pending:    map[string]chan struct{}{},
	}
}
func (d *DatastoreMap) StopAll(ctx context.Context) {
	for _, ds := range d.GetDatastoreAll() {
		_ = ds.Stop(ctx)
	}
}

// withPending runs fn with exclusive lifecycle ownership of name, waiting for
// any in-flight add or delete on name to finish first (or ctx to expire).
func (d *DatastoreMap) withPending(ctx context.Context, name string, fn func() error) error {
	for {
		done, ok := d.tryAcquire(name)
		if ok {
			defer d.release(name)
			return fn()
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// tryAcquire marks name as in flight and returns (nil, true) when idle;
// otherwise it returns the active completion channel and false so callers can wait without holding md.
func (d *DatastoreMap) tryAcquire(name string) (<-chan struct{}, bool) {
	d.md.Lock()
	defer d.md.Unlock()
	if done, busy := d.pending[name]; busy {
		return done, false
	}
	d.pending[name] = make(chan struct{})
	return nil, true
}

// release closes name's completion channel to wake waiting callers and removes its pending entry.
func (d *DatastoreMap) release(name string) {
	d.md.Lock()
	defer d.md.Unlock()
	close(d.pending[name])
	delete(d.pending, name)
}

// pendingDone returns the completion channel for an in-flight operation on name, or nil when idle.
func (d *DatastoreMap) pendingDone(name string) <-chan struct{} {
	d.md.RLock()
	defer d.md.RUnlock()
	return d.pending[name]
}

// WaitPending waits until no add or delete is in flight for name, or ctx expires.
func (d *DatastoreMap) WaitPending(ctx context.Context, name string) error {
	for {
		done := d.pendingDone(name)
		if done == nil {
			return nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// AddDatastore registers ds under its name after waiting for any in-flight lifecycle operation on that name.
func (d *DatastoreMap) AddDatastore(ctx context.Context, ds *datastore.Datastore) error {
	return d.withPending(ctx, ds.Name(), func() error {
		d.md.Lock()
		defer d.md.Unlock()
		if existingDs, _ := d.getDataStore(ds.Name()); existingDs != nil {
			return fmt.Errorf("datastore %s already exists", ds.Name())
		}
		d.datastores[ds.Name()] = ds
		return nil
	})
}

// DeleteDatastore unmaps name and stops and deletes its datastore without holding the map lock.
// If cache deletion fails, the entry is restored so a retry can finish cleanup.
func (d *DatastoreMap) DeleteDatastore(ctx context.Context, name string) error {
	return d.withPending(ctx, name, func() error {
		ds, err := d.takeDataStore(name)
		if err != nil {
			return err
		}
		if err := ds.Stop(ctx); err != nil {
			logf.FromContext(ctx).Error(err, "failed to stop datastore")
		}
		if err := ds.Delete(ctx); err != nil {
			d.putDataStore(name, ds)
			return err
		}
		return nil
	})
}

// takeDataStore removes and returns name from the map so teardown can run outside md.
func (d *DatastoreMap) takeDataStore(name string) (*datastore.Datastore, error) {
	d.md.Lock()
	defer d.md.Unlock()
	ds, err := d.getDataStore(name)
	if err != nil {
		return nil, err
	}
	delete(d.datastores, name)
	return ds, nil
}

// putDataStore restores a datastore entry after a failed delete.
func (d *DatastoreMap) putDataStore(name string, ds *datastore.Datastore) {
	d.md.Lock()
	defer d.md.Unlock()
	d.datastores[name] = ds
}

func (d *DatastoreMap) GetDataStore(name string) (*datastore.Datastore, error) {
	d.md.RLock()
	defer d.md.RUnlock()
	return d.getDataStore(name)
}

func (d *DatastoreMap) GetDatastoreAll() []*datastore.Datastore {
	d.md.RLock()
	defer d.md.RUnlock()
	result := make([]*datastore.Datastore, 0, len(d.datastores))
	for _, x := range d.datastores {
		result = append(result, x)
	}
	return result
}

// getDataStore expects that the mutex d.md is already held
func (d *DatastoreMap) getDataStore(name string) (*datastore.Datastore, error) {
	ds, exists := d.datastores[name]
	if !exists {
		return nil, fmt.Errorf("%w %s", errUnknownDatastore, name)
	}
	return ds, nil
}

func New(ctx context.Context, c *config.Config) (*Server, error) {
	ctx, cancel := context.WithCancel(ctx)
	var s = &Server{
		config: c,
		ctx:    ctx,
		cfn:    cancel,

		datastores: NewDatastoreMap(),

		router:   mux.NewRouter(),
		reg:      prometheus.NewRegistry(),
		gnmiOpts: make([]grpc.DialOption, 0, 2),
	}

	// gRPC server options
	opts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(c.GRPCServer.MaxRecvMsgSize),
	}
	// unary interceptors
	unaryInterceptors := []grpc.UnaryServerInterceptor{
		s.readyInterceptor,
		s.timeoutInterceptor,
		contextLoggingInterceptor(s.ctx),
	}

	streamInterceptors := []grpc.StreamServerInterceptor{
		contextLoggingServerStreamInterceptor(s.ctx),
	}

	if c.Prometheus != nil {
		// add gRPC client interceptors for gNMI
		grpcClientMetrics := grpc_prometheus.NewClientMetrics()
		s.gnmiOpts = append(s.gnmiOpts,
			grpc.WithUnaryInterceptor(grpcClientMetrics.UnaryClientInterceptor()),
			grpc.WithStreamInterceptor(grpcClientMetrics.StreamClientInterceptor()),
		)
		s.reg.MustRegister(grpcClientMetrics)

		// add gRPC server interceptors for the Schema/Data server
		grpcMetrics := grpc_prometheus.NewServerMetrics()
		streamInterceptors = append(streamInterceptors,
			grpcMetrics.StreamServerInterceptor(),
		)

		unaryInterceptors = append(unaryInterceptors, grpcMetrics.UnaryServerInterceptor())
		s.reg.MustRegister(grpcMetrics)
	}

	opts = append(opts,
		grpc.UnaryInterceptor(grpc_middleware.ChainUnaryServer(unaryInterceptors...)),
		grpc.StreamInterceptor(grpc_middleware.ChainStreamServer(streamInterceptors...)),
	)

	if c.GRPCServer.TLS != nil {
		tlsCfg, err := c.GRPCServer.TLS.NewConfig(ctx)
		if err != nil {
			return nil, err
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
	}

	s.srv = grpc.NewServer(opts...)

	// register Data server gRPC Methods
	sdcpb.RegisterDataServerServer(s.srv, s)

	// register Schema server gRPC Methods
	if s.config.GRPCServer.SchemaServer != nil && s.config.GRPCServer.SchemaServer.Enabled {
		sdcpb.RegisterSchemaServerServer(s.srv, s)
	}
	// Enable grpcurl- and tooling-based introspection used by integration tests.
	reflection.Register(s.srv)

	return s, nil
}

func (s *Server) Serve(ctx context.Context) error {
	log := logf.FromContext(ctx)
	l, err := net.Listen("tcp", s.config.GRPCServer.Address)
	if err != nil {
		return err
	}

	if s.config.Prometheus != nil {
		go s.ServeHTTP(ctx)
	}

	go s.startDataServer(ctx)

	log.Info("starting server", "address", s.config.GRPCServer.Address)
	err = s.srv.Serve(l)
	if err != nil {
		return err
	}

	return nil
}

func (s *Server) ServeHTTP(ctx context.Context) {
	log := logf.FromContext(ctx)
	s.router.Handle("/metrics", promhttp.HandlerFor(s.reg, promhttp.HandlerOpts{}))
	s.reg.MustRegister(collectors.NewGoCollector())
	s.reg.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	srv := &http.Server{
		Addr:         s.config.Prometheus.Address,
		Handler:      s.router,
		ReadTimeout:  time.Minute,
		WriteTimeout: time.Minute,
	}
	err := srv.ListenAndServe()
	if err != nil {
		log.Error(err, "HTTP server stopped")
	}
}

func (s *Server) Stop() {
	s.srv.Stop()
	s.datastores.StopAll(s.ctx)
	if s.cacheConn != nil {
		_ = s.cacheConn.Close()
	}
	s.cfn()
}

func (s *Server) startDataServer(ctx context.Context) {
	log := logf.FromContext(ctx)
	wg := new(sync.WaitGroup)
	wg.Add(2)

	// create schemaClient, local or remote, based on config
	go func() {
		defer wg.Done()
		s.createSchemaClient(ctx)
	}()

	// create cacheClient, local or remote, based on config
	go func() {
		defer wg.Done()
		s.createCacheClient(ctx)
	}()

	wg.Wait()
	// init datastores
	s.createInitialDatastores(ctx)
	s.ready = true
	log.Info("data-server ready")
}

func (s *Server) createInitialDatastores(ctx context.Context) {
	log := logf.FromContext(ctx)
	numConfiguredDS := len(s.config.Datastores)
	if numConfiguredDS == 0 {
		return
	}
	wg := new(sync.WaitGroup)
	wg.Add(numConfiguredDS)

	for _, dsCfg := range s.config.Datastores {
		log.V(logf.VDebug).Info("creating datastore", "datastore-name", dsCfg.Name)
		dsCfg.Validation = s.config.Validation.DeepCopy()
		go func(dsCfg *config.DatastoreConfig) {
			defer wg.Done()
			// TODO: propagate error
			ds, err := datastore.New(ctx, dsCfg, s.schemaRegistry, s.cacheClient, s.gnmiOpts...)
			if err != nil {
				log.Error(err, "failed to create datastore")
				return
			}
			err = s.datastores.AddDatastore(ctx, ds)
			if err != nil {
				_ = ds.Discard(ctx)
				log.Error(err, "failed to create datastore")
			}
		}(dsCfg)
	}
	wg.Wait()
	log.Info("configured datastores initialized")
}

func (s *Server) timeoutInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
	ctx, cfn := context.WithTimeout(ctx, s.config.GRPCServer.RPCTimeout)
	defer cfn()
	return handler(ctx, req)
}

func (s *Server) readyInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
	if !s.ready {
		return nil, status.Error(codes.Unavailable, "not ready")
	}
	return handler(ctx, req)
}

func contextLoggingInterceptor(logCtx context.Context) func(context.Context, interface{}, *grpc.UnaryServerInfo, grpc.UnaryHandler) (resp interface{}, err error) {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
		uuidString := uuid.New().String()
		log := logf.FromContext(logCtx).WithValues("grpc-request-uuid", uuidString)
		ctx = logf.IntoContext(ctx, log)

		return handler(ctx, req)
	}
}

func contextLoggingServerStreamInterceptor(ctx context.Context) func(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	return func(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		uuidString := uuid.New().String()
		log := logf.FromContext(ctx).WithValues("grpc-request-uuid", uuidString)
		wss := grpc_middleware.WrapServerStream(ss)
		wss.WrappedContext = logf.IntoContext(wss.WrappedContext, log)

		return handler(srv, wss)
	}

}
