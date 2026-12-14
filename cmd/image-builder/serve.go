// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/HeimdallOS/image-builder/internal/api"
	"github.com/HeimdallOS/image-builder/internal/factory"
	"github.com/HeimdallOS/image-builder/internal/oci"
	"github.com/HeimdallOS/image-builder/internal/service"
	"github.com/HeimdallOS/image-builder/internal/upload"
	"github.com/HeimdallOS/image-builder/recipe/catalog"
)

// shutdownTimeout bounds the graceful shutdown of the HTTP servers.
const shutdownTimeout = 30 * time.Second

type serveFlags struct {
	listen         string
	internalListen string
	publicURL      string
	logLevel       string
	catalogPath    string

	imagerRepository    string
	installerRepository string
	installerArches     []string
	insecureRegistry    bool

	storeDir   string
	s3         s3Flags
	workDir    string
	signing    string
	signingKey string
	cosign     string

	builder             string
	maxConcurrentBuilds int
	buildTimeout        time.Duration
	requestWait         time.Duration
	secureBootDir       string
	kube                kubeFlags
	imageFactoryAPI     bool
}

func serveCommand() *cobra.Command {
	var f serveFlags

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the image build service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return serve(cmd.Context(), &f)
		},
	}

	fs := cmd.Flags()
	fs.StringVar(&f.listen, "listen", ":8080", "address of the public API")
	fs.StringVar(&f.internalListen, "internal-listen", ":8081", "address of the endpoint that build Jobs upload to")
	fs.StringVar(&f.publicURL, "public-url", "", "base URL of the service in iPXE scripts; empty means the URL the client used")
	fs.StringVar(&f.logLevel, "log-level", "info", "log level: debug, info, warn or error")
	fs.StringVar(&f.catalogPath, "catalog", "", "extension catalog to use instead of the embedded one")
	fs.StringVar(&f.imagerRepository, "imager-repository", "ghcr.io/heimdallos/imager", "repository of imager images, one tag per HeimdallOS version")
	fs.StringVar(&f.installerRepository, "installer-repository", "", "repository that holds the built installer images (required)")
	fs.StringSliceVar(&f.installerArches, "installer-arches", []string{"amd64"}, "architectures in an installer index")
	fs.BoolVar(&f.insecureRegistry, "insecure-registry", false, "reach the installer repository over plain HTTP")
	fs.StringVar(&f.storeDir, "store-dir", "", "directory that holds recipes and images, for a single instance")
	f.s3.register(cmd)
	fs.StringVar(&f.workDir, "work-dir", os.TempDir(), "directory for the output of running builds")
	fs.StringVar(&f.signing, "signing", "key", "how artefacts are signed: key, keyless or none")
	fs.StringVar(&f.signingKey, "signing-key", "/var/run/image-builder/signing/cosign.key", "cosign private key for --signing=key; the password comes from COSIGN_PASSWORD")
	fs.StringVar(&f.cosign, "cosign", "cosign", "path of the cosign binary")
	fs.StringVar(&f.builder, "builder", "kubernetes", "where the imager runs: kubernetes (a Job per build) or docker")
	fs.IntVar(&f.maxConcurrentBuilds, "max-concurrent-builds", 2, "builds that run at the same time; others wait")
	fs.DurationVar(&f.buildTimeout, "build-timeout", 20*time.Minute, "time limit of one build, including the wait for a free slot")
	fs.DurationVar(&f.requestWait, "request-wait", 15*time.Minute, "how long a request waits for a build before it gets 202 Accepted")
	fs.StringVar(&f.secureBootDir, "secureboot-dir", "", "directory with the Secure Boot keys, for --builder=docker; empty disables Secure Boot images")
	fs.BoolVar(&f.imageFactoryAPI, "image-factory-api", true, "also serve the Image Factory API: schematics, image paths, network boot paths and installer repositories under their Image Factory names")
	f.kube.register(cmd)

	return cmd
}

func serve(ctx context.Context, f *serveFlags) error {
	logger, err := newLogger(f.logLevel)
	if err != nil {
		return err
	}
	// Syncing stderr fails on some systems and there is nothing to do
	// about it at exit.
	defer func() { _ = logger.Sync() }()

	w, err := f.wire(ctx, logger)
	if err != nil {
		return err
	}

	svc := service.New(w.cfg)
	defer svc.Close()

	server := api.NewServer(svc, w.registry, logger, f.requestWait, f.publicURL)
	if f.imageFactoryAPI {
		server.WithSchematics(factory.NewLayer(w.cfg.Store, svc, w.cfg.Catalog))
	}

	metrics := prometheus.NewRegistry()
	metrics.MustRegister(svc.Collectors()...)
	metrics.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	public := http.NewServeMux()
	public.Handle("/", server.Handler())
	public.Handle("GET /metrics", promhttp.HandlerFor(metrics, promhttp.HandlerOpts{}))
	public.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	internal := http.NewServeMux()
	internal.Handle("PUT /uploads/{build}", w.receiver)

	logger.Info("serving", zap.String("listen", f.listen), zap.String("internal_listen", f.internalListen), zap.String("builder", f.builder))

	return runServers(ctx, logger,
		&http.Server{Addr: f.listen, Handler: public, ReadHeaderTimeout: 10 * time.Second},
		&http.Server{Addr: f.internalListen, Handler: internal, ReadHeaderTimeout: 10 * time.Second},
	)
}

// wiring holds the service configuration and the parts that the HTTP
// servers need besides the service.
type wiring struct {
	cfg      service.Config
	receiver *upload.Receiver
	registry *oci.Repository
}

// wire builds every dependency of the service from the flags.
func (f *serveFlags) wire(ctx context.Context, logger *zap.Logger) (*wiring, error) {
	cat, err := loadCatalog(f.catalogPath)
	if err != nil {
		return nil, err
	}

	if f.installerRepository == "" {
		return nil, errors.New("--installer-repository is required: the service pushes installer images there")
	}

	registry, err := oci.NewRepository(f.installerRepository, f.insecureRegistry)
	if err != nil {
		return nil, err
	}

	store, err := f.newStore(ctx)
	if err != nil {
		return nil, err
	}

	signer, err := f.newSigner()
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(f.workDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating the work directory %s: %w", f.workDir, err)
	}

	receiver := upload.NewReceiver()

	runner, secureBoot, err := f.newRunner(receiver)
	if err != nil {
		return nil, err
	}

	cfg := service.Config{
		Catalog:             cat,
		Store:               store,
		Registry:            registry,
		Imagers:             oci.NewImagers(f.imagerRepository),
		Runner:              runner,
		Signer:              signer,
		Logger:              logger,
		InstallerArches:     f.installerArches,
		MaxConcurrentBuilds: f.maxConcurrentBuilds,
		BuildTimeout:        f.buildTimeout,
		SecureBoot:          secureBoot,
		WorkDir:             f.workDir,
	}

	return &wiring{cfg: cfg, receiver: receiver, registry: registry}, nil
}

func loadCatalog(path string) (*catalog.Catalog, error) {
	if path == "" {
		return catalog.Default()
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading catalog %s: %w", path, err)
	}

	return catalog.Load(data)
}

func newLogger(level string) (*zap.Logger, error) {
	cfg := zap.NewProductionConfig()

	if err := cfg.Level.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("log level %q: %w", level, err)
	}

	logger, err := cfg.Build()
	if err != nil {
		return nil, fmt.Errorf("creating the logger: %w", err)
	}

	return logger, nil
}

// runServers serves until ctx ends or a server fails, then shuts all of
// them down.
func runServers(ctx context.Context, logger *zap.Logger, servers ...*http.Server) error {
	g, ctx := errgroup.WithContext(ctx)

	for _, srv := range servers {
		g.Go(func() error {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("serving on %s: %w", srv.Addr, err)
			}

			return nil
		})
	}

	g.Go(func() error {
		<-ctx.Done()
		logger.Info("shutting down")

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()

		var errs []error
		for _, srv := range servers {
			errs = append(errs, srv.Shutdown(shutdownCtx))
		}

		return errors.Join(errs...)
	})

	return g.Wait()
}
