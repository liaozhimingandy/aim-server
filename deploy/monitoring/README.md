# AIM 独立监控栈

AIM 应用栈（根目录 `docker-compose.yml`）不再内置 Prometheus、Alertmanager、Grafana 和 node-exporter。监控组件在本目录独立部署，AIM 各服务只保留 `/metrics` 指标端点。

## 启动

```bash
cd deploy/monitoring
docker compose up -d
```

默认端口：

- Prometheus：`19091`
- Alertmanager：`19093`
- Grafana：`13000`
- node-exporter：`19100`

## 抓取 AIM 指标

`../../config/prometheus.yml` 已改为 `static_configs`，默认抓取 `127.0.0.1` 上各服务的 `prometheus.ports`。如果 Prometheus 与 AIM 不在同一台机器，请把该文件中的 `127.0.0.1` 改为 AIM 主机地址，或使用可解析的 DNS / Docker 服务名。各服务必须保持 `prometheus.enable: true`，否则没有指标可抓取。

## 说明

- 不再需要 `/prometheus_discovery/*` 接口；AIM 已使用静态服务解析，该接口在非 etcd 模式下返回空列表，已移除。
- Grafana 默认匿名 Admin，仅适合内网或临时环境；对公网开放前请改为账号认证并配置 TLS。
