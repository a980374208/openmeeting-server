package admin

import (
	"context"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	kdisc "github.com/openimsdk/openmeeting-server/pkg/common/discoveryregister"
	ginprom "github.com/openimsdk/openmeeting-server/pkg/common/ginprometheus"
	"github.com/openimsdk/openmeeting-server/pkg/common/prommetrics"
	"github.com/openimsdk/tools/discovery"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
	"github.com/openimsdk/tools/system/program"
	"github.com/openimsdk/tools/utils/datautil"
	"github.com/openimsdk/tools/utils/network"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

type Config struct {
	AdminAPI  config.API
	Discovery config.Discovery
	Share     config.Share
	Redis     config.Redis
	Mongo     config.Mongo
}

func Start(ctx context.Context, index int, config *Config) error {
	if err := config.AdminAPI.EffectiveToken().ValidateSigningSecrets(); err != nil {
		return err
	}
	apiPort, err := datautil.GetElemByIndex(config.AdminAPI.Api.Ports, index)
	if err != nil {
		return err
	}
	prometheusPort, err := datautil.GetElemByIndex(config.AdminAPI.Prometheus.Ports, index)
	if err != nil {
		return err
	}

	var client discovery.SvcDiscoveryRegistry

	// Determine whether zk is passed according to whether it is a clustered deployment
	client, err = kdisc.NewDiscoveryRegister(&config.Discovery)
	if err != nil {
		return errs.WrapMsg(err, "failed to register discovery service")
	}

	var promMiddleware []gin.HandlerFunc
	var metricsSrv *http.Server
	if config.AdminAPI.Prometheus.Enable {
		p := ginprom.NewPrometheus("app", prommetrics.GetGinCusMetrics("AdminApi"))
		promMiddleware = append(promMiddleware, p.HandlerFunc())
		metricsSrv = p.NewMetricsServer(fmt.Sprintf(":%d", prometheusPort))
	}

	router, cleanup, err := newAdminGinRouter(ctx, client, config, promMiddleware...)
	if err != nil {
		client.Close()
		return err
	}
	defer func() {
		if cleanup != nil {
			cleanup()
		}
		if client != nil {
			client.Close()
		}
	}()

	errCh := make(chan error, 2)
	if metricsSrv != nil {
		go func() {
			if err := metricsSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				errCh <- errs.WrapMsg(err, fmt.Sprintf("prometheus start err: %d", prometheusPort))
			}
		}()
	}
	address := net.JoinHostPort(network.GetListenIP(config.AdminAPI.Api.ListenIP), strconv.Itoa(apiPort))

	server := http.Server{
		Addr:              address,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.CInfo(ctx, "Admin API server is initializing", "address", address, "apiPort", apiPort, "prometheusPort", prometheusPort)
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- errs.WrapMsg(err, fmt.Sprintf("admin api start err: %s", server.Addr))
		}
	}()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)

	var exitErr error
	select {
	case <-sigs:
		program.SIGTERMExit()
	case exitErr = <-errCh:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil && exitErr == nil {
		exitErr = errs.WrapMsg(err, "shutdown err")
	}
	if metricsSrv != nil {
		if err := metricsSrv.Shutdown(shutdownCtx); err != nil && exitErr == nil {
			exitErr = errs.WrapMsg(err, "prometheus shutdown err")
		}
	}
	return exitErr
}
