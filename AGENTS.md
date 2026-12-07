# SilenceCut Agent Guide

## 软件功能

- 单窗口音视频静音过滤与剪辑台：批量导入本地音视频，自动识别停顿和气口，使用「慢」「中等」「快」预设或自定义阈值、前后留白和仅首尾过滤。
- 主波形支持缩放、平移、选区、播放指针、边界微调、保留/移除和撤销重做；试听可切换过滤后与原始，试听默认跳过移除段。Windows 任务栏缩略图提供播放、暂停和停止，窗口最小化时继续试听音轨。
- `.silencecut` 项目保存素材路径、源文件大小与修改时间、媒体信息、自动和手工切点、过滤设置、当前素材、游标、视图和选区；支持恢复快照、缺失素材重定位和单实例打开。
- 导出当前素材、全部素材或原始选区；视频为 H.264/AAC MP4，音频为 24 位 PCM WAV；HDR 素材转为 SDR，视频优先硬件编码并在失败时回退软件路径。
- Windows amd64 和 macOS arm64 桌面应用，安装包内置 FFmpeg，运行时不依赖系统 FFmpeg CLI。

## 代码地图

- `main.go`：`app`、`asset` 和后台任务状态，窗口启动、单实例文件打开、素材导入/选择、过滤编排、进度和错误状态。
- `view.go`：根布局、主题 token、顶栏、素材栏、编辑器、活动行和快捷键接线。
- `waveform.go`、`waveform_draw.go`：时间轴交互状态、缩放/平移、选区与拖动、边界微调、波形和总览绘制及列缓存。
- `preview.go`、`audio_preview.go`、`thumbbar.go`：试听生命周期、源文件校验、播放/定位、过滤后视频跳段、保留 PCM 流式试听、Windows 任务栏和最小化试听。
- `project.go`、`project_windows.go`、`project_darwin.go`：`.silencecut` 文档版本与校验、原子保存、冲突锁、恢复快照、素材加载/重定位及平台差异。
- `export.go`：当前素材、全部素材和原始选区的导出编排，素材快照、输出目录和错误汇总；实际编码在 `internal/media`。
- `internal/timeline`：源素材微秒坐标、区间和剪辑、静音过滤、撤销历史、波形金字塔。该包不依赖 UI 或 FFmpeg。
- `internal/media`：唯一 FFmpeg/cgo 边界，负责探测、音轨选择、静音检测、波形分析、PCM 解码、编码、HDR、硬件回退和临时文件发布。C 实现位于 `input.c`、`output.c`。
- `commands.go`、`icons.go`：命令面板，以及图标按钮、分段控件和动作样式。
- `instance.go`、`install_smoke.go`、`scripts/`：进程实例锁、安装冒烟验证、FFmpeg 构建、打包和安装检查。
- 测试按入口、视图、项目、时间轴和媒体分层；完整媒体测试依赖本机 `ffmpeg` 和 `ffprobe`，缺失时会跳过。

关键数据流：素材过滤从 `internal/media` 取得媒体信息、音轨和自动切点，写入 `timeline.History`；`History.Clips` 同时驱动波形、试听、导出和项目保存。项目载入按源文件戳和媒体参数校验素材，音轨选择从 `media.Info` 传入波形、过滤、试听和导出。

## 项目约束

- 原生 Go + Mygo 桌面应用，仅支持 Windows amd64 和 macOS arm64。FFmpeg 随应用分发，运行时不依赖外部 FFmpeg CLI。
- UI 改动先读 `DESIGN.md`。保留原生窗口行为、现有快捷键和关键操作；图标按钮必须有可访问名称，界面不显示悬停提示气泡，试听默认跳过移除段。
- FFmpeg/cgo 只放在 `internal/media`。应用编排、项目持久化和导出流程在 `main.go`、`project.go`、`export.go`，试听在 `audio_preview.go`，时间轴 UI 在 `view.go`、`waveform.go`、`icons.go`。
- `internal/timeline` 使用源素材微秒坐标，区间为 `[Start, End)`。过滤、撤销、选区和波形都依赖这一约定。
- 导出先写目标目录内的临时文件，成功后再发布；不得覆盖同名结果。视频优先使用硬件路径，失败时保留软件回退。

## 按需上下文

- UI 方向、视觉系统和交互约束：`DESIGN.md`。
- 用户行为、安装、构建环境、可选集成测试和基准：`README.md`。
- 几何、焦点、快捷键和状态转换以代码与测试为准；代码地图只维护模块边界和关键数据流，不复制函数清单。

## 验证与交付

- Go 改动运行 `go test ./...` 和 `go vet ./...`；Windows 加 `-tags mygo_nowebview`，并按 README 配置 FFmpeg SDK 环境。
- 完整媒体测试依赖本机 `ffmpeg` 和 `ffprobe`；缺失时测试会跳过，不能用跳过结果证明导出路径已验证。
- UI 改动优先运行 view/entrypoint 测试，提交前仍运行完整 Go 测试；测试覆盖最小窗口、布局、焦点和主要交互。
- 源码改动验证后在当前平台运行 `sh scripts/package.sh`。
- 验证通过后用中文提交信息提交。
