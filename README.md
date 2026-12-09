# VideoServer

把电影放进电脑的媒体目录，安卓电视从家庭局域网点播。电脑负责识别片源、转换视频和音频。磁盘长期只保存原片。

## 开发指导

以一台电脑服务一台电视为首版目标。目录列表、播放决策和会话生命周期由 Go 负责，媒体探测交给 ffprobe，实时转换交给 FFmpeg。电视以影片的绝对时间显示进度。拖动到缓存外的位置时，服务器从目标时间附近读取原片并重新起播。

| 模块 | 职责 |
| --- | --- |
| `cmd/videoserver` | 解析启动参数、定位工具、启动 HTTP 服务并处理退出 |
| `internal/media` | 扫描媒体目录、生成稳定影片 ID、探测音视频轨、选择播放方式 |
| `internal/playback` | 启停 FFmpeg、等待首个分片、限制缓存、回收闲置会话 |
| `internal/server` | 提供片单、播放会话、原片范围读取和 HLS 分片接口 |

### 播放规格

默认转码目标为 H.264 8-bit 4:2:0、最高 1920×1080、30 fps，音频为 AAC-LC 双声道。窄幅、小尺寸片源保持比例。PQ / HLG 片源转换为 SDR，要求 FFmpeg 包含 zscale 和 tonemap 滤镜。首版使用 libx264 软件编码，实际实时性能取决于电脑和片源。使用首条非封面视频轨和首条音轨，支持无声影片。多音轨选择、字幕和 GPU 编码尚待扩展。

符合保守兼容条件的 MP4 可以交给电视直接硬解；其余文件统一走转码。电视端可在点播时指定强制转码，用于设备无法播放的原片。HLS 使用约 2 秒的 MPEG-TS 分片、有限长度的播放列表和滚动清理。暂停或退出时 App 释放会话，恢复时从记录的位置重新请求。服务器在长时间没有媒体请求时也会回收会话。每次启动只接管本进程的临时目录。

## 在电脑上运行

需要 Go 1.24 或更新版本，以及带 libx264 的 FFmpeg 7.1 或更新版本（ffmpeg 和 ffprobe 同一发行包）。在 PowerShell 中进入项目目录后运行：

```powershell
go build -o videoserver.exe ./cmd/videoserver
.\videoserver.exe -media "D:\Movies" -listen ":8090"
```

如果已有本次构建的 Windows 目录，直接运行 `.\dist\videoserver.exe -media "D:\Movies"`。可用 `-ffmpeg` 和 `-ffprobe` 指定工具路径；默认先查找服务程序同目录，再查找 PATH。将 `D:\Movies` 替换成现有的影片文件夹。电视通过 `http://电脑的局域网IP:8090` 访问。服务面向受信任的家庭局域网，无需账号。开发时可使用 `-listen "127.0.0.1:8090"`。

## 电视 App 接口

| 请求 | 行为 |
| --- | --- |
| `GET /api/videos` | 刷新目录，返回含 `id`、`name`、`relativePath`、`size` 的影片数组 |
| `POST /api/playback` | 请求 JSON 如 `{"videoId":"影片ID","startSeconds":0,"forceTranscode":false}`，创建播放会话 |
| `GET /stream/{session}/index.m3u8` | 读取转码会话播放列表，分片地址相对于该 URL |
| `GET /stream/{session}/original` | 读取直放会话原片，支持 HTTP Range |
| `DELETE /api/playback/{session}` | 停止该会话并释放临时分片，可重复调用 |

创建成功返回 `sessionId`、`mode`（`direct` 或 `hls`）、`url`、`durationSeconds`、`startSeconds`。将相对 URL 拼到服务基址后交给播放器。HLS 会话在首个分片可用后返回。客户端同时只发起一次创建请求；新会话会替换旧会话。准备失败时返回非 2xx 状态和 JSON `error`。

直放模式下播放器按整片时间 seek。HLS 窗口只覆盖当前正在转码的一段，App 用 `durationSeconds` 自行绘制整部电影的进度条。首次从窗口开头播放；需要跳转时，用目标绝对秒数重新 POST，再加载新 URL。暂停时记住影片时间并 DELETE，继续时重新 POST。HLS 播放器应记录已播放的时长（含窗口滑动造成的偏移），以 `startSeconds` 为基准；避免把滚动窗口内的位置直接当成影片位置。影片结束后释放会话。

## 验收

开发环境执行 `go test ./...`。将 ffmpeg 和 ffprobe 加入 PATH 后，集成测试会生成临时样片并检查真实播放接口。HLS 返回的 `programStart` 是首个分片的节目时间。App 可根据当前窗口起始节目时间与它的差值，加上窗口内位置和 `startSeconds`，计算影片的绝对进度。

1. 把常见 MP4 和一部需要转码的影片放入目录，刷新列表，在电视端分别起播。
2. 观察转码首帧等待时间、输出音视频规格及连续播放情况。用高码率 4K 原片验证家用电脑的实时速度。
3. 拖到影片后段，确认画面、声音和进度对应目标时间。测试暂停恢复、连续切片和接近片尾的位置。
4. 停止或放置会话到过期，检查 FFmpeg 退出、临时分片被清理、原片仍可用。

参考资料：[FFmpeg 转码](https://ffmpeg.org/ffmpeg.html) · [FFmpeg HLS](https://ffmpeg.org/ffmpeg-formats.html#hls-2) · [Android 播放格式](https://developer.android.com/media/media3/exoplayer/supported-formats)
