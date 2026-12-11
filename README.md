# Edge TTS API

一个纯 Go 的小型 Edge Read Aloud TTS 服务。它将 Edge 的私有 WebSocket 协议封装为 HTTP API，并提供内嵌配置与试听页面。

> Edge 接口不是公开、带 SLA 的 API。微软可能修改协议或限制流量；面向公网时应放在认证、访问控制和限流之后。

## 运行

```sh
go run ./cmd/edge-tts -config ./data/config.yaml
```

访问 `http://localhost:8080/` 可以选择默认声音、修改参数并试听。首次启动会自动创建配置文件：

```yaml
voice: ""
rate: +0%
volume: +0%
pitch: +0Hz
```

`voice` 故意没有默认值。未选择声音时，未指定 `voice` 的合成请求返回 `400`；避免服务在操作者未确认音色时意外合成。

## Docker

```sh
docker build -t edge-tts-api .
docker run --rm -p 8080:8080 -v "$PWD/data:/data" edge-tts-api
```

将同一个目录挂载到 Kubernetes 的 `/data` 即可持久化 `config.yaml`。也可以通过 `CONFIG_PATH` 指定其它路径，`LISTEN_ADDR` 指定监听地址。

## API

`GET /api/config` 返回当前配置。

`PUT /api/config` 立即更新内存与 YAML 文件：

```json
{
  "voice": "zh-CN-XiaoxiaoNeural",
  "rate": "+0%",
  "volume": "+0%",
  "pitch": "+0Hz"
}
```

`GET /api/voices` 直接向 Edge 查询当前可用音色，不做缓存。

`POST /api/tts` 接受 JSON（也兼容表单）并流式返回 `audio/mpeg`。未给出的 `voice`、`rate`、`volume`、`pitch` 使用当前配置，因此试听或单次调用可以临时覆盖它们而不修改文件：

```sh
curl -X POST http://localhost:8080/api/tts \
  -H 'Content-Type: application/json' \
  -d '{"text":"你好，欢迎使用语音服务。","voice":"zh-CN-XiaoxiaoNeural","rate":"+10%"}' \
  --output sample.mp3
```

Edge 按 IP 限制新建 WebSocket 握手的频率（超出返回 `429`），但允许在一条连接上连续合成多段。因此服务只维护一条到 Edge 的长连接，合成请求在它上面排队执行；连接空闲 90 秒或存活 10 分钟后会换新。每段文本先完整合成再返回，失败时（握手 `429`、连接中断等）最多重试 10 次、退避上限 5 秒，因此不会返回重复或残缺的段落。日志以 `req` 关联同一次请求，以 `conn` 关联同一条 Edge 连接，不记录正文。

参数使用 Edge 的带符号格式：`rate` 和 `volume` 例如 `-20%`、`+0%`、`+50%`，`pitch` 例如 `-10Hz`、`+0Hz`、`+20Hz`。
