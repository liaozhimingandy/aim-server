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

package main

import (
	"context"
	"flag"
	"fmt"
	"io/ioutil"
	"log"
	"os"
	"path/filepath"
	"time"

	"aim/aim-server/pkg/common/cmd"
	"aim/aim-server/pkg/common/config"
	"aim/aim-server/pkg/common/storage/database/pg"
	"aim/aim-server/pkg/common/storage/kafka"
	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/aim-im/aim-tools/discovery/etcd"
	"github.com/aim-im/aim-tools/discovery/zookeeper"
	"github.com/aim-im/aim-tools/s3/s3std"
	"github.com/aim-im/aim-tools/system/program"
)

const maxRetry = 180

func CheckZookeeper(ctx context.Context, config *config.ZooKeeper) error {
	// Temporary disable logging
	originalLogger := log.Default().Writer()
	log.SetOutput(ioutil.Discard)
	defer log.SetOutput(originalLogger) // Ensure logging is restored
	return zookeeper.Check(ctx, config.Address, config.Schema, zookeeper.WithUserNameAndPassword(config.Username, config.Password))
}

func CheckEtcd(ctx context.Context, config *config.Etcd) error {
	return etcd.Check(ctx, config.Address, "/check_aim_component",
		true,
		etcd.WithDialTimeout(10*time.Second),
		etcd.WithMaxCallSendMsgSize(20*1024*1024),
		etcd.WithUsernameAndPassword(config.Username, config.Password))
}

func CheckPostgres(ctx context.Context, cfg *config.Postgres) error {
	db, err := pg.Open(ctx, *cfg)
	if err != nil {
		return err
	}
	defer db.Pool.Close()
	return db.Pool.Ping(ctx)
}

func CheckRedis(ctx context.Context, config *config.Redis) error {
	return redisutil.Check(ctx, config.Build())
}

func CheckObjectStorage(ctx context.Context, cfg *config.ObjectStorage) error {
	return s3std.Check(ctx, cfg.Build())
}

func CheckKafka(ctx context.Context, conf *config.Kafka) error {
	return kafka.CheckHealth(ctx, conf.Build())
}

func initConfig(configDir string) (*config.Postgres, *config.Redis, *config.Kafka, *config.ObjectStorage, *config.Discovery, error) {
	var (
		postgresConfig      = &config.Postgres{}
		redisConfig         = &config.Redis{}
		kafkaConfig         = &config.Kafka{}
		objectStorageConfig = &config.ObjectStorage{}
		discovery           = &config.Discovery{}
		thirdConfig         = &config.Third{}
	)
	err := config.LoadConfig(filepath.Join(configDir, cmd.PostgresConfigFileName), cmd.ConfigEnvPrefixMap[cmd.PostgresConfigFileName], postgresConfig)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}

	err = config.LoadConfig(filepath.Join(configDir, cmd.RedisConfigFileName), cmd.ConfigEnvPrefixMap[cmd.RedisConfigFileName], redisConfig)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}

	err = config.LoadConfig(filepath.Join(configDir, cmd.KafkaConfigFileName), cmd.ConfigEnvPrefixMap[cmd.KafkaConfigFileName], kafkaConfig)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}

	err = config.LoadConfig(filepath.Join(configDir, cmd.AimRPCThirdCfgFileName), cmd.ConfigEnvPrefixMap[cmd.AimRPCThirdCfgFileName], thirdConfig)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}

	if thirdConfig.Object.Enable == "s3" {
		err = config.LoadConfig(filepath.Join(configDir, cmd.ObjectStorageConfigFileName), cmd.ConfigEnvPrefixMap[cmd.ObjectStorageConfigFileName], objectStorageConfig)
		if err != nil {
			return nil, nil, nil, nil, nil, err
		}
	} else {
		objectStorageConfig = nil
	}
	err = config.LoadConfig(filepath.Join(configDir, cmd.DiscoveryConfigFilename), cmd.ConfigEnvPrefixMap[cmd.DiscoveryConfigFilename], discovery)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	return postgresConfig, redisConfig, kafkaConfig, objectStorageConfig, discovery, nil
}

func main() {
	var index int
	var configDir string
	flag.IntVar(&index, "i", 0, "Index number")
	defaultConfigDir := filepath.Join("..", "..", "..", "..", "..", "config")
	flag.StringVar(&configDir, "c", defaultConfigDir, "Configuration dir")
	flag.Parse()

	fmt.Printf("%s Index: %d, Config Path: %s\n", filepath.Base(os.Args[0]), index, configDir)

	postgresConfig, redisConfig, kafkaConfig, objectStorageConfig, zookeeperConfig, err := initConfig(configDir)
	if err != nil {
		program.ExitWithError(err)
	}

	ctx := context.Background()
	err = performChecks(ctx, postgresConfig, redisConfig, kafkaConfig, objectStorageConfig, zookeeperConfig, maxRetry)
	if err != nil {
		// Assume program.ExitWithError logs the error and exits.
		// Replace with your error handling logic as necessary.
		program.ExitWithError(err)
	}
}

func performChecks(ctx context.Context, postgresConfig *config.Postgres, redisConfig *config.Redis, kafkaConfig *config.Kafka, objectStorageConfig *config.ObjectStorage, discovery *config.Discovery, maxRetry int) error {
	checksDone := make(map[string]bool)

	checks := map[string]func(ctx context.Context) error{
		"Postgres": func(ctx context.Context) error {
			return CheckPostgres(ctx, postgresConfig)
		},
		"Redis": func(ctx context.Context) error {
			return CheckRedis(ctx, redisConfig)
		},
		"Kafka": func(ctx context.Context) error {
			return CheckKafka(ctx, kafkaConfig)
		},
	}
	if objectStorageConfig != nil {
		checks["ObjectStorage"] = func(ctx context.Context) error {
			return CheckObjectStorage(ctx, objectStorageConfig)
		}
	}
	if discovery.Enable == "etcd" {
		checks["Etcd"] = func(ctx context.Context) error {
			return CheckEtcd(ctx, &discovery.Etcd)
		}
	} else if discovery.Enable == "zookeeper" {
		checks["Zookeeper"] = func(ctx context.Context) error {
			return CheckZookeeper(ctx, &discovery.ZooKeeper)
		}
	}

	for i := 0; i < maxRetry; i++ {
		allSuccess := true
		for name, check := range checks {
			if !checksDone[name] {
				if err := check(ctx); err != nil {
					fmt.Printf("%s check failed: %v\n", name, err)
					allSuccess = false
				} else {
					fmt.Printf("%s check succeeded.\n", name)
					checksDone[name] = true
				}
			}
		}

		if allSuccess {
			fmt.Println("All components checks passed successfully.")
			return nil
		}

		time.Sleep(1 * time.Second)
	}

	return fmt.Errorf("not all components checks passed successfully after %d attempts", maxRetry)
}
