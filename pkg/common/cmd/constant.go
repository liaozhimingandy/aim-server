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
	"strings"
)

var (
	FileName                      string
	NotificationFileName          string
	ShareFileName                 string
	WebhooksConfigFileName        string
	LocalCacheConfigFileName      string
	KafkaConfigFileName           string
	RedisConfigFileName           string
	PostgresConfigFileName        string
	ObjectStorageConfigFileName   string
	LogConfigFileName             string
	AimAPICfgFileName             string
	AimCronTaskCfgFileName        string
	AimMsgGatewayCfgFileName      string
	AimMsgTransferCfgFileName     string
	AimPushCfgFileName            string
	AimRPCAuthCfgFileName         string
	AimRPCConversationCfgFileName string
	AimRPCFriendCfgFileName       string
	AimRPCGroupCfgFileName        string
	AimRPCQRCfgFileName           string
	AimRPCMsgCfgFileName          string
	AimRPCThirdCfgFileName        string
	AimRPCUserCfgFileName         string
	AimRTCCfgFileName             string
	DiscoveryConfigFilename       string
)

var ConfigEnvPrefixMap map[string]string

func init() {
	FileName = "config.yaml"
	NotificationFileName = "notification.yml"
	ShareFileName = "share.yml"
	WebhooksConfigFileName = "webhooks.yml"
	LocalCacheConfigFileName = "local-cache.yml"
	KafkaConfigFileName = "kafka.yml"
	RedisConfigFileName = "redis.yml"
	PostgresConfigFileName = "postgres.yml"
	ObjectStorageConfigFileName = "object-storage.yml"
	LogConfigFileName = "log.yml"
	AimAPICfgFileName = "aim-api.yml"
	AimCronTaskCfgFileName = "aim-crontask.yml"
	AimMsgGatewayCfgFileName = "aim-msggateway.yml"
	AimMsgTransferCfgFileName = "aim-msgtransfer.yml"
	AimPushCfgFileName = "aim-push.yml"
	AimRPCAuthCfgFileName = "aim-rpc-auth.yml"
	AimRPCConversationCfgFileName = "aim-rpc-conversation.yml"
	AimRPCFriendCfgFileName = "aim-rpc-friend.yml"
	AimRPCGroupCfgFileName = "aim-rpc-group.yml"
	AimRPCQRCfgFileName = "aim-rpc-qr.yml"
	AimRPCMsgCfgFileName = "aim-rpc-msg.yml"
	AimRPCThirdCfgFileName = "aim-rpc-third.yml"
	AimRPCUserCfgFileName = "aim-rpc-user.yml"
	AimRTCCfgFileName = "aim-rtc.yml"
	DiscoveryConfigFilename = "discovery.yml"

	ConfigEnvPrefixMap = make(map[string]string)
	fileNames := []string{
		FileName, NotificationFileName, ShareFileName, WebhooksConfigFileName,
		KafkaConfigFileName, RedisConfigFileName,
		PostgresConfigFileName, ObjectStorageConfigFileName, LogConfigFileName,
		AimAPICfgFileName, AimCronTaskCfgFileName, AimMsgGatewayCfgFileName,
		AimMsgTransferCfgFileName, AimPushCfgFileName, AimRPCAuthCfgFileName,
		AimRPCConversationCfgFileName, AimRPCFriendCfgFileName, AimRPCGroupCfgFileName, AimRPCQRCfgFileName,
		AimRPCMsgCfgFileName, AimRPCThirdCfgFileName, AimRPCUserCfgFileName, AimRTCCfgFileName, DiscoveryConfigFilename,
	}

	for _, fileName := range fileNames {
		envKey := strings.TrimSuffix(strings.TrimSuffix(fileName, ".yml"), ".yaml")
		envKey = "AIMENV_" + envKey
		envKey = strings.ToUpper(strings.ReplaceAll(envKey, "-", "_"))
		ConfigEnvPrefixMap[fileName] = envKey
	}

	// RTC 配置统一使用 RTC_* 环境变量（如 RTC_LIVEKITURL / RTC_LIVEKITAPIKEY /
	// RTC_LIVEKITAPISECRET），不使用 AIMENV_AIM_RTC_* 前缀。
	ConfigEnvPrefixMap[AimRTCCfgFileName] = "RTC"
}

const (
	FlagConf          = "config_folder_path"
	FlagTransferIndex = "index"
)
