# self-movecar

参考 [lesnolie/movecar](https://github.com/lesnolie/movecar) 实现的超轻量自托管挪车通知系统。

- 单文件 Go 标准库（零第三方依赖），静态编译打包至 `scratch` 镜像（约 6~8 MB），运行时内存约 4~8 MB。
- 使用 `docker compose` 一键部署，无需数据库或 Redis（状态存内存并自动 TTL 过期）。
- 原生支持 Bark 推送通知（支持多设备、紧急告警级别、持续响铃、自定义音效与图标）。

## 功能

- 请求者扫码页面（`/`）：快捷留言、GPS 定位（WGS-84 自动转 GCJ-02）、无位置延迟发送、轮询等待车主确认、查看车主高德/Apple 地图位置、再次通知、可选备用电话。
- 车主确认页面（`/owner-confirm`）：查看对方留言与高德/Apple 地图位置，一键确认并回传车主位置。

## 快速部署

```bash
cp .env.example .env
# 编辑 .env，填入 BARK_URL（如有反向代理建议同时填 PUBLIC_URL）
docker compose up -d --build
```

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `HOST_PORT` | `8080` | 宿主机映射端口 |
| `BARK_URL` | （必填） | Bark 推送地址，支持英文逗号分隔多个地址，如 `https://api.day.app/xxx` |
| `PUBLIC_URL` | 空 | 公网访问根地址（如 `https://car.example.com`），留空则自动从请求头推导 |
| `PHONE_NUMBER` | 空 | 备用联系电话，留空时隐藏拨号按钮 |
| `DELAY_SECONDS` | `30` | 请求者未分享位置时的延迟通知秒数 |
| `BARK_GROUP` | `MoveCar` | Bark 通知分组 |
| `BARK_LEVEL` | `critical` | Bark 通知级别（`active`/`timeSensitive`/`passive`/`critical`） |
| `BARK_SOUND` | `minuet` | Bark 推送铃声 |
| `BARK_CALL` | `1` | Bark 持续响铃（`1` 开启，`0` 关闭） |
| `BARK_ICON` | Flaticon 汽车图标 | Bark 通知图标 URL |
