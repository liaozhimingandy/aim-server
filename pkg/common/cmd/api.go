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

package cmd

import (
	"context"

	"aim/aim-server/internal/api"
	"aim/aim-server/version"
	"github.com/aim-im/aim-tools/system/program"
	"github.com/spf13/cobra"
)

type ApiCmd struct {
	*RootCmd
	ctx       context.Context
	configMap map[string]any
	apiConfig *api.Config
}

func NewApiCmd() *ApiCmd {
	var apiConfig api.Config
	ret := &ApiCmd{apiConfig: &apiConfig}
	ret.configMap = map[string]any{
		AimAPICfgFileName:           &apiConfig.API,
		ShareFileName:               &apiConfig.Share,
		DiscoveryConfigFilename:     &apiConfig.Discovery,
		PostgresConfigFileName:      &apiConfig.Postgres,
		RedisConfigFileName:         &apiConfig.Redis,
		AimRTCCfgFileName:           &apiConfig.RTC,
		ObjectStorageConfigFileName: &apiConfig.ObjectStorage,
		AimPushCfgFileName:          &apiConfig.Push,
	}
	ret.RootCmd = NewRootCmd(program.GetProcessName(), WithConfigMap(ret.configMap))
	ret.ctx = context.WithValue(context.Background(), "version", version.Version)
	ret.Command.RunE = func(cmd *cobra.Command, args []string) error {
		return ret.runE()
	}
	return ret
}

func (a *ApiCmd) Exec() error {
	return a.Execute()
}

func (a *ApiCmd) runE() error {
	// 官方账号广播推送复用 AIM 既有离线推送配置（aim-push.yml + 同目录的 FCM 凭据）。
	a.apiConfig.FcmConfigPath = a.ConfigPath()
	return api.Start(a.ctx, a.Index(), a.apiConfig)
}
