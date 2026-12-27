package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"aim/aim-server/version"

	"github.com/aim-im/aim-tools/db/redisutil"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// healthProbeTimeout 是单个依赖探针的超时时间。
// 探针是并行执行的，所以 /readyz 的整体耗时上限约为一个 timeout，不会随依赖数量线性增长。
const healthProbeTimeout = 2 * time.Second

var (
	errPostgresNotInitialized      = errors.New("postgres pool not initialized")
	errObjectStorageNotInitialized = errors.New("object storage client not initialized")
	errRedisNotConfigured          = errors.New("redis not configured")
)

// healthCheck 是一个具名依赖探针；probe 返回 nil 表示该依赖可用。
type healthCheck struct {
	name  string
	probe func(ctx context.Context) error
}

// HealthApi 提供两个给监控用的端点：
//
//	GET /healthz  —— 存活探针（liveness），只证明 HTTP 服务本身还能响应，不查依赖。
//	GET /readyz   —— 就绪探针（readiness），并行探测 API 直接依赖的 PostgreSQL / Redis / 对象存储；
//	                 全部通过返回 200，任一失败返回 503 并在 checks 里给出失败原因与耗时。
//
// 两个端点都不需要 token、也不需要 operationID 请求头，属于对外只读端点，
// 便于 Docker HEALTHCHECK、K8s liveness/readiness、UptimeRobot 之类的监控直接调用。
type HealthApi struct {
	service   string
	version   string
	startedAt time.Time

	checks []healthCheck

	// rdb 懒加载：Redis 客户端在第一次探活时才创建，避免影响 API 启动耗时。
	rdbMu  sync.Mutex
	rdb    redis.UniversalClient
	rdbCfg func() (redis.UniversalClient, error)
	rdbErr error
}

type healthCheckResult struct {
	Status    string `json:"status"`
	LatencyMS int64  `json:"latencyMs"`
	Error     string `json:"error,omitempty"`
}

// newHealthAPI 依据 API 实际持有的依赖构造健康检查。
// sticker 是 API 里唯一已经建立的 PostgreSQL 连接池与对象存储客户端持有者，直接复用，避免重复建连接。
func newHealthAPI(sticker *StickerApi, cfg *Config) *HealthApi {
	h := &HealthApi{
		service:   "aim-api",
		version:   version.Version,
		startedAt: time.Now(),
	}
	if cfg != nil {
		redisCfg := cfg.Redis
		h.rdbCfg = func() (redis.UniversalClient, error) {
			return redisutil.NewRedisClient(context.Background(), redisCfg.Build())
		}
	}

	// PostgreSQL：用连接池 Ping，能同时验证「网络可达 + 认证通过 + 库存在」。
	h.checks = append(h.checks, healthCheck{
		name: "postgres",
		probe: func(ctx context.Context) error {
			if sticker == nil || sticker.db == nil || sticker.db.Pool == nil {
				return errPostgresNotInitialized
			}
			return sticker.db.Pool.Ping(ctx)
		},
	})

	// Redis：首次探活时建客户端，之后复用；Ping 失败会在下一次探活时重新 Ping（客户端自身带重连）。
	h.checks = append(h.checks, healthCheck{
		name:  "redis",
		probe: h.probeRedis,
	})

	// 对象存储：表情包二进制已经全部搬到对象存储，它挂了等于表情、图片等素材全不可用。
	// 用 HEAD 一个不存在的哨兵 key：404 说明「桶存在且凭据可用」，这比 HEAD 桶本身更少受权限策略影响。
	if cfg != nil && cfg.ObjectStorage.Bucket != "" {
		h.checks = append(h.checks, healthCheck{
			name: "objectStorage",
			probe: func(ctx context.Context) error {
				if sticker == nil || sticker.objects == nil {
					return errObjectStorageNotInitialized
				}
				// HEAD 一个不存在的哨兵 key：IsNotFound 被 Exists 归为 (false, nil)，
				// 也就是「请求被对象存储正常处理了」，桶与凭据都可用。
				_, err := sticker.objects.Exists(ctx, "sticker/official/.healthcheck")
				return err
			},
		})
	}

	return h
}

func (h *HealthApi) probeRedis(ctx context.Context) error {
	h.rdbMu.Lock()
	defer h.rdbMu.Unlock()
	if h.rdb == nil {
		if h.rdbCfg == nil {
			return errRedisNotConfigured
		}
		client, err := h.rdbCfg()
		if err != nil {
			h.rdbErr = err
			return err
		}
		h.rdb = client
		h.rdbErr = nil
	}
	return h.rdb.Ping(ctx).Err()
}

// Healthz 是存活探针：只要进程还能处理 HTTP 就返回 200。
func (h *HealthApi) Healthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":        "ok",
		"service":       h.service,
		"version":       h.version,
		"uptimeSeconds": int64(time.Since(h.startedAt).Seconds()),
		"time":          time.Now().UTC().Format(time.RFC3339),
	})
}

// Readyz 是就绪探针：并行探测所有依赖，全部可用返回 200，任一不可用返回 503。
func (h *HealthApi) Readyz(c *gin.Context) {
	ctx := c.Request.Context()
	results := make(map[string]healthCheckResult, len(h.checks))
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		ready = true
	)
	for _, check := range h.checks {
		wg.Add(1)
		go func(check healthCheck) {
			defer wg.Done()
			probeCtx, cancel := context.WithTimeout(ctx, healthProbeTimeout)
			defer cancel()
			start := time.Now()
			err := check.probe(probeCtx)
			res := healthCheckResult{Status: "ok", LatencyMS: time.Since(start).Milliseconds()}
			if err != nil {
				res.Status = "fail"
				res.Error = err.Error()
			}
			mu.Lock()
			defer mu.Unlock()
			results[check.name] = res
			if err != nil {
				ready = false
			}
		}(check)
	}
	wg.Wait()

	status, label := http.StatusOK, "ok"
	if !ready {
		status, label = http.StatusServiceUnavailable, "fail"
	}
	c.JSON(status, gin.H{
		"status":  label,
		"service": h.service,
		"version": h.version,
		"checks":  results,
		"time":    time.Now().UTC().Format(time.RFC3339),
	})
}
