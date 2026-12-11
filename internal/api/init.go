// Copyright © 2023 OpenIM. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package api

import (
	"context"
	"fmt"
	"github.com/openimsdk/openmeeting-server/pkg/common/config"
	"github.com/openimsdk/tools/utils/datautil"
	"github.com/openimsdk/tools/utils/network"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	kdisc "github.com/openimsdk/openmeeting-server/pkg/common/discoveryregister"
	ginprom "github.com/openimsdk/openmeeting-server/pkg/common/ginprometheus"
	"github.com/openimsdk/openmeeting-server/pkg/common/prommetrics"
	"github.com/openimsdk/tools/discovery"
	"github.com/openimsdk/tools/errs"
	"github.com/openimsdk/tools/log"
	"github.com/openimsdk/tools/system/program"
)

type Config struct {
	API       config.API
	Discovery config.Discovery
	Share     config.Share
	Redis     config.Redis
	Rtc       config.RTC
}

func Start(ctx context.Context, index int, config *Config) error {
	if err := config.API.EffectiveToken().ValidateSigningSecrets(); err != nil {
		return err
	}
	apiPort, err := datautil.GetElemByIndex(config.API.Api.Ports, index)
	if err != nil {
		return err
	}
	prometheusPort, err := datautil.GetElemByIndex(config.API.Prometheus.Ports, index)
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
	if config.API.Prometheus.Enable {
		p := ginprom.NewPrometheus("app", prommetrics.GetGinCusMetrics("Api"))
		promMiddleware = append(promMiddleware, p.HandlerFunc())
		metricsSrv = p.NewMetricsServer(fmt.Sprintf(":%d", prometheusPort))
	}

	router, wsGateway, cleanup := newGinRouter(client, config, promMiddleware...)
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
	address := net.JoinHostPort(network.GetListenIP(config.API.Api.ListenIP), strconv.Itoa(apiPort))

	server := http.Server{
		Addr:              address,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.CInfo(ctx, "API server is initializing", "address", address, "apiPort", apiPort, "prometheusPort", prometheusPort)
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- errs.WrapMsg(err, fmt.Sprintf("api start err: %s", server.Addr))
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
	if wsGateway != nil {
		wsGateway.Close()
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
