# self-movecar

参考 [lesnolie/movecar](https://github.com/lesnolie/movecar) 实现的超轻量自托管挪车通知系统。

- 单文件 Go 标准库（零第三方依赖），静态编译打包至 `scratch` 镜像（约 10 MB），运行时内存约 2~6 MB。
- 使用 `docker compose` 一键部署，无需数据库或 Redis。
- `.env` 仅需配置后台密码与监听地址/端口，Bark 推送与其余业务参数全部在 `/admin` 网页后台可视化配置并持久化至 `./data/config.json`。

## 功能

- 请求者扫码页面（`/`）：快捷留言、GPS 定位（WGS-84 自动转 GCJ-02）、无位置延迟发送、轮询等待车主确认、查看车主高德/Apple 地图位置、再次通知、可选备用电话。
- 车主确认页面（`/owner-confirm`）：查看对方留言与高德/Apple 地图位置，一键确认并回传车主位置。
- 管理后台（`/admin`）：密码登录，配置 Bark 推送地址（支持多设备逗号分隔）、公网访问地址、备用电话、无位置延迟秒数、分组/级别/铃声/持续响铃/图标，支持一键发送 Bark 测试通知。

## 快速部署

```bash
cp .env.example .env
# 编辑 .env，设置 ADMIN_PASSWORD、LISTEN_ADDR、LISTEN_PORT
docker compose up -d --build
```

启动后访问 `http://<你的地址>/admin`，使用 `.env` 中的 `ADMIN_PASSWORD` 登录并配置 Bark 推送地址即可。

## `.env` 配置项

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `ADMIN_PASSWORD` | （必填） | `/admin` 管理后台登录密码 |
| `LISTEN_ADDR` | `127.0.0.1` | 宿主机监听地址（配反代推荐 `127.0.0.1`，直连对外改 `0.0.0.0`） |
| `LISTEN_PORT` | `8080` | 宿主机监听端口 |
