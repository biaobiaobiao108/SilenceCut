# SilenceCut Agent Guide

## 项目约束

- 原生 Go + Mygo 桌面应用，仅支持 Windows amd64 和 macOS arm64。FFmpeg 随应用分发，运行时不依赖外部 FFmpeg CLI。
- UI 改动先读 `DESIGN.md`。保留原生窗口行为、现有快捷键和关键操作；图标按钮必须有可访问名称，界面不显示悬停提示气泡，试听默认跳过移除段。
- FFmpeg/cgo 只放在 `internal/media`。应用编排、项目持久化和导出流程在 `main.go`、`project.go`、`export.go`，试听在 `audio_preview.go`，时间轴 UI 在 `view.go`、`waveform.go`、`icons.go`。
- `internal/timeline` 使用源素材微秒坐标，区间为 `[Start, End)`。过滤、撤销、选区和波形都依赖这一约定。
- 导出先写目标目录内的临时文件，成功后再发布；不得覆盖同名结果。视频优先使用硬件路径，失败时保留软件回退。

## 按需上下文

- UI 方向、视觉系统和交互约束：`DESIGN.md`。
- 用户行为、安装、构建环境、可选集成测试和基准：`README.md`。
- 几何、焦点、快捷键和状态转换以代码与测试为准；不要维护容易漂移的文件/函数清单。

## 验证与交付

- Go 改动运行 `go test ./...` 和 `go vet ./...`；Windows 加 `-tags mygo_nowebview`，并按 README 配置 FFmpeg SDK 环境。
- 完整媒体测试依赖本机 `ffmpeg` 和 `ffprobe`；缺失时测试会跳过，不能用跳过结果证明导出路径已验证。
- UI 改动优先运行 view/entrypoint 测试，提交前仍运行完整 Go 测试；测试覆盖最小窗口、布局、焦点和主要交互。
- 源码改动验证后在当前平台运行 `sh scripts/package.sh`。
- 验证通过后用中文提交信息提交。
