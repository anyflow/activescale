// cmd/activescale/main.go
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/spf13/pflag"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
	basecmd "sigs.k8s.io/custom-metrics-apiserver/pkg/cmd"

	"activescale/internal/envoy"
	adapterprovider "activescale/internal/provider"
	redisstore "activescale/internal/redis"
)

const (
	metricsConnectionMaxAge   = 5 * time.Minute
	metricsConnectionAgeGrace = 5 * time.Second
	readinessTimeout          = 2 * time.Second
	defaultMetricTTL          = 20 * time.Second
	minimumMetricTTL          = 10 * time.Second
	defaultSummaryInterval    = 30 * time.Second
	minimumSummaryInterval    = 5 * time.Second
)

func main() {
	var (
		redisAddr string
		ttl       time.Duration
		grpcPort  string
	)
	cmd := &basecmd.AdapterBase{FlagSet: pflag.CommandLine}
	klog.InitFlags(nil)
	pflag.CommandLine.AddGoFlagSet(flag.CommandLine)
	cmd.Flags()
	defaultRedisAddr := envOr("REDIS_ADDR", "redis:6379")
	defaultRedisContext := envOr("REDIS_CONTEXT", "activescale:tcn")
	defaultGRPCPort := envOr("GRPC_PORT", "9000")
	defaultGRPCMaxRecvMsgSize := envInt("GRPC_MAX_RECV_MSG_SIZE", 32*1024*1024)
	defaultTTL := envDuration("METRIC_TTL", defaultMetricTTL)
	summaryInterval := envDuration("LOG_METRICS_SUMMARY_INTERVAL", defaultSummaryInterval)

	if envVerbosity := os.Getenv("LOG_VERBOSITY"); envVerbosity != "" {
		if err := pflag.CommandLine.Set("v", envVerbosity); err != nil {
			klog.Fatalf("invalid LOG_VERBOSITY: %v", err)
		}
	}

	pflag.CommandLine.StringVar(&redisAddr, "redis-addr", defaultRedisAddr, "redis address")
	redisContext := defaultRedisContext
	pflag.CommandLine.DurationVar(&ttl, "ttl", defaultTTL, "metric TTL (e.g. 20s)")
	pflag.CommandLine.StringVar(&grpcPort, "grpc-port", defaultGRPCPort, "envoy metrics gRPC listen port")
	if err := pflag.CommandLine.Parse(os.Args); err != nil {
		klog.Fatalf("parse flags: %v", err)
	}
	defer klog.Flush()
	ttl = durationWithMinimum("METRIC_TTL/--ttl", ttl, minimumMetricTTL, defaultMetricTTL)
	summaryInterval = durationWithMinimum("LOG_METRICS_SUMMARY_INTERVAL", summaryInterval, minimumSummaryInterval, defaultSummaryInterval)
	klog.Infof("starting activescale init")
	klog.Infof("config grpc_port=%s grpc_max_recv_msg_size=%d redis_addr=%s redis_context=%s ttl=%s log_verbosity=%s summary_interval=%s",
		grpcPort, defaultGRPCMaxRecvMsgSize, redisAddr, redisContext, ttl, pflag.CommandLine.Lookup("v").Value.String(), summaryInterval)

	// redis
	klog.Infof("initializing redis client")
	redisTLS := envBool("REDIS_TLS", false)
	var tlsConfig *tls.Config
	if redisTLS {
		tlsConfig = &tls.Config{
			InsecureSkipVerify: envBool("REDIS_TLS_INSECURE", false),
		}
		klog.Infof("redis tls enabled=%t insecure=%t ca_file_set=%t",
			redisTLS, tlsConfig.InsecureSkipVerify, os.Getenv("REDIS_CA_FILE") != "")
		if caFile := os.Getenv("REDIS_CA_FILE"); caFile != "" {
			caPEM, err := os.ReadFile(caFile)
			if err != nil {
				klog.Fatalf("read REDIS_CA_FILE: %v", err)
			}
			certPool := x509.NewCertPool()
			if !certPool.AppendCertsFromPEM(caPEM) {
				klog.Fatal("failed to parse REDIS_CA_FILE PEM")
			}
			tlsConfig.RootCAs = certPool
		}
	}
	// Redis Cluster returns MOVED replies unless the client supports cluster redirection.
	// Keep the config surface area small: require a single explicit env var.
	//
	// REDIS_CLUSTER=true  -> use ClusterClient
	// REDIS_CLUSTER=false -> use Client
	if _, ok := os.LookupEnv("REDIS_CLUSTER"); !ok {
		klog.Fatal("missing Redis mode config: set REDIS_CLUSTER=true|false")
	}
	redisCluster := envBool("REDIS_CLUSTER", false)

	var rdb redis.Cmdable
	if redisCluster {
		klog.Infof("redis mode=cluster addr=%s", redisAddr)
		rdb = redis.NewClusterClient(&redis.ClusterOptions{
			Addrs:                 []string{redisAddr},
			TLSConfig:             tlsConfig,
			ContextTimeoutEnabled: true,
		})
	} else {
		klog.Infof("redis mode=standalone addr=%s", redisAddr)
		rdb = redis.NewClient(&redis.Options{
			Addr:                  redisAddr,
			TLSConfig:             tlsConfig,
			ContextTimeoutEnabled: true,
		})
	}

	store := redisstore.New(rdb, ttl, redisContext, redisCluster)
	klog.Infof("redis client initialized")

	// 1) gRPC sink server
	klog.Infof("initializing envoy metrics gRPC server")
	go func() {
		lis, err := net.Listen("tcp", ":"+grpcPort)
		if err != nil {
			klog.Fatalf("grpc listen: %v", err)
		}
		klog.Infof("envoy metrics gRPC port bound addr=:%s", grpcPort)
		gs := newMetricsGRPCServer(defaultGRPCMaxRecvMsgSize, metricsConnectionMaxAge, metricsConnectionAgeGrace)
		envoy.NewMetricsServer(store, summaryInterval).Register(gs)
		klog.Infof("envoy metrics gRPC listening on %s", ":"+grpcPort)
		if err := gs.Serve(lis); err != nil {
			klog.Fatalf("grpc serve: %v", err)
		}
	}()

	// 2) custom-metrics apiserver
	// framework는 보통 HTTPS + authn/authz + APIService 연동을 처리.
	// 여기서는 “provider만 주입”하는 최소 형태로 작성합니다.
	klog.Infof("initializing custom metrics provider")
	cfg, err := cmd.ClientConfig()
	if err != nil {
		klog.Fatalf("kube config: %v", err)
	}
	klog.Infof("kube config initialized")
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		klog.Fatalf("kube client: %v", err)
	}
	klog.Infof("kube client initialized")

	podsProvider := adapterprovider.NewPodsProvider(kube, store, summaryInterval)
	cmd.WithCustomMetrics(podsProvider)
	metricsServer, err := cmd.Server()
	if err != nil {
		klog.Fatalf("adapter server: %v", err)
	}
	checkMetricsAPI, err := metricsAPIReadinessCheck(metricsServer.GenericAPIServer.LoopbackClientConfig)
	if err != nil {
		klog.Fatalf("adapter readiness client: %v", err)
	}

	go func() {
		if err := cmd.Run(context.Background()); err != nil {
			klog.Fatalf("adapter run: %v", err)
		}
	}()

	// 프로세스 유지 (liveness/readiness endpoints)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", readinessHandler(readinessTimeout,
		readinessCheck{"Redis PING", func(ctx context.Context) error { return rdb.Ping(ctx).Err() }},
		readinessCheck{"Kubernetes /version", func(ctx context.Context) error {
			_, err := kube.DiscoveryClient.ServerVersionWithContext(ctx)
			return err
		}},
		readinessCheck{"Custom Metrics HTTPS /readyz", checkMetricsAPI},
	))
	klog.Fatalf("http server error: %v", http.ListenAndServe(":18080", mux))
}

func newMetricsGRPCServer(maxRecvMsgSize int, maxConnectionAge, maxConnectionAgeGrace time.Duration) *grpc.Server {
	return grpc.NewServer(grpc.MaxRecvMsgSize(maxRecvMsgSize), grpc.KeepaliveParams(keepalive.ServerParameters{
		MaxConnectionAge:      maxConnectionAge,
		MaxConnectionAgeGrace: maxConnectionAgeGrace,
	}))
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(v)
	if err != nil {
		klog.Fatalf("invalid %s: %v", key, err)
	}
	return parsed
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(v)
	if err != nil {
		klog.Fatalf("invalid %s: %v", key, err)
	}
	return parsed
}

func durationWithMinimum(setting string, value, minimum, fallback time.Duration) time.Duration {
	if value < minimum {
		klog.Warningf("%s=%s is below the minimum of %s, using default %s", setting, value, minimum, fallback)
		return fallback
	}
	return value
}

func envInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(v)
	if err != nil {
		klog.Fatalf("invalid %s: %v", key, err)
	}
	return parsed
}
