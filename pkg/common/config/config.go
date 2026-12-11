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

package config

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/openimsdk/tools/db/mongoutil"
	"github.com/openimsdk/tools/db/redisutil"
)

//go:embed version
var Version string

type Log struct {
	StorageLocation     string `mapstructure:"storageLocation"`
	RotationTime        uint   `mapstructure:"rotationTime"`
	RemainRotationCount uint   `mapstructure:"remainRotationCount"`
	RemainLogLevel      int    `mapstructure:"remainLogLevel"`
	IsStdout            bool   `mapstructure:"isStdout"`
	IsJson              bool   `mapstructure:"isJson"`
	IsSimplify          bool   `mapstructure:"isSimplify"`
	WithStack           bool   `mapstructure:"withStack"`
}

type Mongo struct {
	URI         string   `mapstructure:"uri"`
	Address     []string `mapstructure:"address"`
	Database    string   `mapstructure:"database"`
	Username    string   `mapstructure:"username"`
	Password    string   `mapstructure:"password"`
	MaxPoolSize int      `mapstructure:"maxPoolSize"`
	MaxRetry    int      `mapstructure:"maxRetry"`
}

type Share struct {
	RpcRegisterName RpcRegisterName `mapstructure:"rpcRegisterName"`
}

type TokenConfig struct {
	Secret                    string         `mapstructure:"secret"`
	PreviousSecrets           []string       `mapstructure:"previousSecrets"`
	Expires                   int            `mapstructure:"expire"`
	AccessExpireSeconds       int            `mapstructure:"accessExpireSeconds"`
	LegacyAccessExpireSeconds int            `mapstructure:"legacyAccessExpireSeconds"`
	RefreshExpireDays         int            `mapstructure:"refreshExpireDays"`
	MaxSessionLifetimeDays    int            `mapstructure:"maxSessionLifetimeDays"`
	RefreshGraceSeconds       int            `mapstructure:"refreshGraceSeconds"`
	AccessVersionGraceSeconds int            `mapstructure:"accessVersionGraceSeconds"`
	AllowLegacyToken          *bool          `mapstructure:"allowLegacyToken"`
	MaxActiveSessions         map[string]int `mapstructure:"maxActiveSessions"`
}

func (t TokenConfig) ValidateSigningSecrets() error {
	for _, key := range append([]string{t.Secret}, t.PreviousSecrets...) {
		if len(strings.TrimSpace(key)) < 32 {
			return fmt.Errorf("configure a private JWT signing secret of at least 32 bytes for each key")
		}
	}
	return nil
}

func (t TokenConfig) Normalized(fallbackSecret string, fallbackExpireDays int) TokenConfig {
	out := t
	if out.Secret == "" {
		out.Secret = fallbackSecret
	}
	if out.Expires <= 0 {
		out.Expires = fallbackExpireDays
	}
	if out.AccessExpireSeconds <= 0 {
		out.AccessExpireSeconds = 7200
	}
	if out.LegacyAccessExpireSeconds <= 0 {
		if out.Expires > 0 {
			out.LegacyAccessExpireSeconds = out.Expires * 86400
		} else {
			out.LegacyAccessExpireSeconds = 86400
		}
	}
	if out.RefreshExpireDays <= 0 {
		out.RefreshExpireDays = 30
	}
	if out.MaxSessionLifetimeDays <= 0 {
		out.MaxSessionLifetimeDays = 180
	}
	if out.RefreshGraceSeconds <= 0 {
		out.RefreshGraceSeconds = 60
	}
	if out.AccessVersionGraceSeconds <= 0 {
		out.AccessVersionGraceSeconds = 30
	}
	if out.AllowLegacyToken == nil {
		v := true
		out.AllowLegacyToken = &v
	}
	if len(out.MaxActiveSessions) == 0 {
		out.MaxActiveSessions = map[string]int{
			"desktop": 1,
			"mobile":  1,
			"web":     2,
		}
	}
	return out
}

type API struct {
	Secret         string      `mapstructure:"secret"`
	Expire         int         `mapstructure:"expire"`
	Token          TokenConfig `mapstructure:"token"`
	OrgFounders    []string    `mapstructure:"orgFounders"`
	TrustedProxies []string    `mapstructure:"trustedProxies"`
	Api            struct {
		ListenIP string `mapstructure:"listenIP"`
		Ports    []int  `mapstructure:"ports"`
	} `mapstructure:"api"`
	Prometheus struct {
		Enable     bool   `mapstructure:"enable"`
		Ports      []int  `mapstructure:"ports"`
		GrafanaURL string `mapstructure:"grafanaURL"`
	} `mapstructure:"prometheus"`
}

func (a API) EffectiveToken() TokenConfig {
	return a.Token.Normalized(a.Secret, a.Expire)
}

type Prometheus struct {
	Enable bool  `mapstructure:"enable"`
	Ports  []int `mapstructure:"ports"`
}

type User struct {
	RPC struct {
		RegisterIP string `mapstructure:"registerIP"`
		ListenIP   string `mapstructure:"listenIP"`
		Ports      []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Token      TokenConfig `mapstructure:"token"`
	Prometheus Prometheus  `mapstructure:"prometheus"`
}

func (u User) EffectiveToken() TokenConfig {
	return u.Token.Normalized("", 1)
}

type Meeting struct {
	RPC struct {
		RegisterIP string `mapstructure:"registerIP"`
		ListenIP   string `mapstructure:"listenIP"`
		Ports      []int  `mapstructure:"ports"`
	} `mapstructure:"rpc"`
	Prometheus Prometheus `mapstructure:"prometheus"`
	Push       PushConfig `mapstructure:"push"`
}

type MiPushConfig struct {
	Enable      bool   `mapstructure:"enable"`
	AppSecret   string `mapstructure:"appSecret"`
	PackageName string `mapstructure:"packageName"`
	Endpoint    string `mapstructure:"endpoint"`
	ChannelID   string `mapstructure:"channelID"`
}

type FCMConfig struct {
	Enable             bool   `mapstructure:"enable"`
	ProjectID          string `mapstructure:"projectID"`
	ServiceAccountFile string `mapstructure:"serviceAccountFile"`
	ServiceAccountJSON string `mapstructure:"serviceAccountJSON"`
	TokenURI           string `mapstructure:"tokenURI"`
	EndpointBase       string `mapstructure:"endpointBase"`
}

type WebhookPushConfig struct {
	Enable bool   `mapstructure:"enable"`
	URL    string `mapstructure:"url"`
	Secret string `mapstructure:"secret"`
}

type ReservedPushConfig struct {
	Enable bool `mapstructure:"enable"`
}

type PushConfig struct {
	Enable     bool               `mapstructure:"enable"`
	TimeoutSec int                `mapstructure:"timeoutSec"`
	MiPush     MiPushConfig       `mapstructure:"mipush"`
	FCM        FCMConfig          `mapstructure:"fcm"`
	Webhook    WebhookPushConfig  `mapstructure:"webhook"`
	HMS        ReservedPushConfig `mapstructure:"hms"`
	OPPO       ReservedPushConfig `mapstructure:"oppo"`
	Vivo       ReservedPushConfig `mapstructure:"vivo"`
	Honor      ReservedPushConfig `mapstructure:"honor"`
	APNsVoIP   ReservedPushConfig `mapstructure:"apnsVoip"`
	OHOSPush   ReservedPushConfig `mapstructure:"ohosPush"`
}

type RTC struct {
	SignalListen           string   `mapstructure:"signalListen"`
	URL                    []string `mapstructure:"url"`
	ApiKey                 string   `mapstructure:"apiKey"`
	ApiSecret              string   `mapstructure:"apiSecret"`
	InnerURL               string   `mapstructure:"innerURL"`
	JoinTokenExpireSeconds int      `mapstructure:"joinTokenExpireSeconds"`
	EmptyTimeoutSeconds    uint32   `mapstructure:"emptyTimeoutSeconds"`
}

type Redis struct {
	Address        []string `mapstructure:"address"`
	Username       string   `mapstructure:"username"`
	Password       string   `mapstructure:"password"`
	EnablePipeline bool     `mapstructure:"enablePipeline"`
	ClusterMode    bool     `mapstructure:"clusterMode"`
	DB             int      `mapstructure:"storage"`
	MaxRetry       int      `mapstructure:"MaxRetry"`
}

type RpcRegisterName struct {
	User    string `mapstructure:"user"`
	Meeting string `mapstructure:"meeting"`
}

type Discovery struct {
	Enable string `mapstructure:"enable"`
	Etcd   Etcd   `mapstructure:"etcd"`
}

type Etcd struct {
	RootDirectory string   `mapstructure:"rootDirectory"`
	Address       []string `mapstructure:"address"`
	Username      string   `mapstructure:"username"`
	Password      string   `mapstructure:"password"`
}

func (m *Mongo) Build() *mongoutil.Config {
	return &mongoutil.Config{
		Uri:         m.URI,
		Address:     m.Address,
		Database:    m.Database,
		Username:    m.Username,
		Password:    m.Password,
		MaxPoolSize: m.MaxPoolSize,
		MaxRetry:    m.MaxRetry,
	}
}

func (r *Redis) Build() *redisutil.Config {
	return &redisutil.Config{
		ClusterMode: r.ClusterMode,
		Address:     r.Address,
		Username:    r.Username,
		Password:    r.Password,
		DB:          r.DB,
		MaxRetry:    r.MaxRetry,
	}
}
