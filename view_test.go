package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func TestLongWaveformNavigation(t *testing.T) {
	duration := int64(317) * timeline.Second
	item := &asset{
		name: "五分钟口播.m4a",
		info: media.Info{Duration: duration, Rate: 48000, Channels: 1},
	}
	for start := int64(0); start < duration; start += 6 * timeline.Second {
		end := min(start+5*timeline.Second, duration)
		item.history.Clips = append(item.history.Clips, timeline.Clip{Span: timeline.Span{Start: start, End: end}, Keep: true})
		if end < min(start+6*timeline.Second, duration) {
			item.history.Clips = append(item.history.Clips, timeline.Clip{Span: timeline.Span{Start: end, End: end + timeline.Second}})
		}
	}
	for i := range int(duration * 48000 / timeline.Second / timeline.PeakSamples) {
		peak := int16(500 * math.Abs(math.Sin(float64(i)/17)) * math.Abs(math.Sin(float64(i)/63)))
		if i%1125 >= 937 {
			peak = 0
		}
		item.peaks = append(item.peaks, timeline.Peak{Min: -peak, Max: peak})
	}
	item.waveform = timeline.BuildWaveform(item.peaks)
	if item.waveform.Amplitude < 250 || item.waveform.Amplitude > 550 {
		t.Fatalf("quiet material scale = %g", item.waveform.Amplitude)
	}
	a := &app{assets: []*asset{item}, selected: item, opts: filterOptions{preset: "慢"}}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	overview, _ := view.Find("全局波形")
	if wave.W == 0 || overview.W == 0 || a.detailLength(duration) != 30*timeline.Second {
		t.Fatalf("initial timeline = %v %v, %d µs", wave, overview, a.detailLength(duration))
	}
	a.setZoom(10 * timeline.Second)
	view.Frame()
	slider, _ := view.AccessByRole(ui.RoleSlider, "全局波形")
	if slider.Step != 2.5 || !strings.Contains(slider.Value, "至 00:10.000") {
		t.Fatal(slider)
	}
	a.setZoom(30 * timeline.Second)
	a.viewStart = 5 * timeline.Second
	view.Frame()
	view.Wheel(ui.Point{X: wave.X + wave.W/2, Y: wave.Y + wave.H/2}, 90, 0, false, 0)
	if a.viewStart <= 5*timeline.Second {
		t.Fatalf("horizontal wheel did not move the view forward: %d µs", a.viewStart)
	}
	forward := a.viewStart
	view.Wheel(ui.Point{X: wave.X + wave.W/2, Y: wave.Y + wave.H/2}, -45, 0, false, 0)
	if a.viewStart >= forward {
		t.Fatalf("horizontal wheel did not move the view back: %d µs", a.viewStart)
	}
	a.viewStart = 0
	near := func(got, want, tolerance int64) {
		t.Helper()
		if got < want-tolerance || got > want+tolerance {
			t.Fatalf("got %d µs, want %d ± %d", got, want, tolerance)
		}
	}
	view.ClickAt(ui.Point{X: wave.X + wave.W/2, Y: wave.Y + wave.H/2})
	near(a.position, 15*timeline.Second, 40_000)
	if err := view.Click("放大波形"); err != nil {
		t.Fatal(err)
	}
	near(a.detailLength(duration), 20*timeline.Second, 0)
	near(a.viewStart, 5*timeline.Second, 40_000)
	zoom, ok := view.Find("波形缩放")
	if !ok {
		t.Fatal("zoom slider is missing")
	}
	view.ClickAt(ui.Point{X: zoom.X + zoom.W*.25, Y: zoom.Y + zoom.H/2})
	if a.detailLength(duration) <= 20*timeline.Second {
		t.Fatalf("zoom slider did not zoom out: %d µs", a.detailLength(duration))
	}
	view.ClickAt(ui.Point{X: overview.X + overview.W*.5, Y: overview.Y + overview.H/2})
	near(a.position, duration/2, 500_000)
	near(a.viewStart, a.position-a.detailLength(duration)/2, 500_000)
	priorView, priorPosition := a.viewStart, a.position
	view.PressButton(ui.Point{X: overview.X + overview.W*.5, Y: overview.Y + overview.H/2}, 0, 1)
	view.MoveTo(ui.Point{X: overview.X + overview.W*.58, Y: overview.Y + overview.H/2})
	view.ReleaseButton(ui.Point{X: overview.X + overview.W*.58, Y: overview.Y + overview.H/2}, 0)
	near(a.viewStart, priorView+int64(float64(duration)*.08), 500_000)
	near(a.position, priorPosition, 0)

	a.viewStart, a.viewLength = 0, 30*timeline.Second
	view.Frame()
	x := func(second float32) float32 { return wave.X + wave.W*second/30 }
	view.PressButton(ui.Point{X: x(5), Y: wave.Y + rulerHeight + 4}, 0, 1)
	view.MoveTo(ui.Point{X: x(5.5), Y: wave.Y + rulerHeight + 4})
	view.ReleaseButton(ui.Point{X: x(5.5), Y: wave.Y + rulerHeight + 4}, 0)
	near(item.history.Clips[0].End, 5_500_000, 40_000)
	if !item.history.CanUndo() {
		t.Fatal("moving a boundary must be undoable")
	}
	if err := view.Click("撤销"); err != nil {
		t.Fatal(err)
	}
	near(item.history.Clips[0].End, 5_000_000, 0)
	view.PressButton(ui.Point{X: x(1), Y: wave.Y + wave.H/2}, 0, 1)
	view.MoveTo(ui.Point{X: x(2), Y: wave.Y + wave.H/2})
	view.ReleaseButton(ui.Point{X: x(2), Y: wave.Y + wave.H/2}, 0)
	near(a.selection.Start, timeline.Second, 40_000)
	near(a.selection.End, 2*timeline.Second, 40_000)
	if err := view.Click("移除"); err != nil || item.history.Clips[1].Keep {
		t.Fatalf("range editing failed: %v, %+v", err, item.history.Clips[:3])
	}
	near(item.history.Clips[1].Start, timeline.Second, 40_000)
	near(item.history.Clips[1].End, 2*timeline.Second, 40_000)
}

func TestTimelineChromeLayout(t *testing.T) {
	for _, size := range [][2]int{{930, 690}, {1180, 790}, {1600, 900}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			item := &asset{
				name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second, Rate: 48000, Channels: 1},
				history: timeline.History{Clips: []timeline.Clip{
					{Span: timeline.Span{End: 3 * timeline.Second}, Keep: true},
					{Span: timeline.Span{Start: 3 * timeline.Second, End: 5 * timeline.Second}},
				}},
			}
			a := &app{assets: []*asset{item}, selected: item, opts: defaultFilterOptions()}
			view := ui.NewTester(a.view, float32(size[0]), float32(size[1]))

			group, ok := view.AccessByRole(ui.RoleRadioGroup, "试听模式")
			first, firstOK := view.AccessByRole(ui.RoleRadio, "过滤后")
			second, secondOK := view.AccessByRole(ui.RoleRadio, "原始")
			gap, inset := float32(controlGap), float32(controlGap+1)
			if !ok || !firstOK || !secondOK || group.Bounds.H != 30 || first.Bounds.H != 24 || second.Bounds.H != 24 ||
				!first.Checked || second.Checked ||
				first.Bounds.X != group.Bounds.X+inset || first.Bounds.Y != group.Bounds.Y+inset ||
				second.Bounds.X != first.Bounds.X+first.Bounds.W+gap ||
				group.Bounds.X+group.Bounds.W != second.Bounds.X+second.Bounds.W+inset {
				t.Fatalf("mode control geometry: group=%+v first=%+v second=%+v", group.Bounds, first.Bounds, second.Bounds)
			}

			toolbar, ok := view.Find("时间轴工具")
			if !ok || toolbar.H != 40 || toolbar.X != sideWidth+1+workspaceInset || toolbar.X+toolbar.W != float32(size[0]-workspaceInset) {
				t.Fatalf("toolbar geometry: %+v", toolbar)
			}
			button := func(name string) ui.Rect {
				t.Helper()
				control, ok := view.AccessByRole(ui.RoleButton, name)
				if !ok || control.Bounds.H != controlHeight || control.Bounds.Y+control.Bounds.H/2 != toolbar.Y+toolbar.H/2 {
					t.Fatalf("toolbar button %q: %+v in %+v", name, control.Bounds, toolbar)
				}
				return control.Bounds
			}
			play, stop := button("播放"), button("停止")
			keep, discard, invert := button("保留"), button("移除"), button("反转短段")
			undo, redo, sample := button("撤销"), button("重做"), button("采集游标处音量")
			zoomOut, zoomIn := button("缩小波形"), button("放大波形")
			zoom, ok := view.AccessByRole(ui.RoleSlider, "波形缩放")
			if !ok || zoom.Bounds.Y+zoom.Bounds.H/2 != toolbar.Y+toolbar.H/2 {
				t.Fatalf("zoom slider: %+v in %+v", zoom.Bounds, toolbar)
			}
			assertGap := func(left, right ui.Rect, want float32) {
				t.Helper()
				if got := right.X - (left.X + left.W); got != want {
					t.Fatalf("gap between %+v and %+v = %g, want %g", left, right, got, want)
				}
			}
			assertGap(play, stop, gap)
			assertGap(stop, keep, sectionGap)
			assertGap(keep, discard, gap)
			assertGap(discard, invert, gap)
			assertGap(invert, undo, sectionGap)
			assertGap(undo, redo, gap)
			assertGap(redo, sample, sectionGap)
			assertGap(zoomOut, zoom.Bounds, gap)
			assertGap(zoom.Bounds, zoomIn, gap)

			img := view.Image()
			right := int(toolbar.X + toolbar.W - 2)
			if got, want := img.RGBAAt(right, int(toolbar.Y+1)), img.RGBAAt(right, int(toolbar.Y-1)); got != want {
				t.Fatalf("toolbar has a full-row surface or border: %v, background %v", got, want)
			}

			if err := view.Focus("过滤后"); err != nil || !view.Focused("过滤后") {
				t.Fatalf("focus filtered mode: %v", err)
			}
			if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
				saveView(t, view, filepath.Join(folder, fmt.Sprintf("timeline-focus-%d.png", size[0])))
			}
			view.Key(0, ui.KeyRight)
			if !a.originalPreview || !view.Focused("原始") {
				t.Fatalf("right key did not choose original mode: original=%t focused=%v", a.originalPreview, view.Focused("原始"))
			}
			if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
				saveView(t, view, filepath.Join(folder, fmt.Sprintf("timeline-original-%d.png", size[0])))
			}
		})
	}
}

func TestTimelineAccessibility(t *testing.T) {
	item := &asset{
		name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second, Rate: 48000, Channels: 1},
		history: timeline.History{Clips: []timeline.Clip{
			{Span: timeline.Span{End: 3 * timeline.Second}, Keep: true},
			{Span: timeline.Span{Start: 3 * timeline.Second, End: 5 * timeline.Second}},
		}},
	}
	a := &app{
		opts: defaultFilterOptions(), assets: []*asset{item}, selected: item,
		timelineState: timelineState{
			position: timeline.Second, viewStart: timeline.Second, viewLength: 2 * timeline.Second,
			selection: timeline.Span{Start: 1_500_000, End: 2 * timeline.Second},
		},
	}
	view := ui.NewTester(a.view, 1180, 790)
	wave, ok := view.AccessByRole(ui.RoleSlider, "音频波形和播放位置")
	if !ok || wave.Min != 0 || wave.Max != 5 || wave.Now != 1 ||
		!strings.Contains(wave.Value, "00:01.000") || !strings.Contains(wave.Value, "选区 00:01.500 至 00:02.000") {
		t.Fatalf("waveform accessibility = %+v", wave)
	}
	overview, ok := view.AccessByRole(ui.RoleSlider, "全局波形")
	if !ok || overview.Min != 0 || overview.Max != 5 || overview.Now != 1 ||
		!strings.Contains(overview.Value, "视窗 00:01.000 至 00:03.000") {
		t.Fatalf("overview accessibility = %+v", overview)
	}
}

func TestEscapeClearsSelectionOnlyOnWaveform(t *testing.T) {
	item := &asset{
		name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second, Rate: 48000, Channels: 1},
		history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: 5 * timeline.Second}, Keep: true}}},
	}
	selection := timeline.Span{Start: 1 * timeline.Second, End: 2 * timeline.Second}
	a := &app{
		opts: defaultFilterOptions(), assets: []*asset{item}, selected: item,
		timelineState: timelineState{selection: selection},
	}
	view := ui.NewTester(a.view, 1180, 790)
	if err := view.Focus("保存项目"); err != nil {
		t.Fatal(err)
	}
	view.Key(0, ui.KeyEscape)
	if a.selection != selection {
		t.Fatalf("Escape outside the waveform cleared the selection: %+v", a.selection)
	}
	if err := view.Focus("音频波形和播放位置"); err != nil {
		t.Fatal(err)
	}
	view.Key(0, ui.KeyEscape)
	if a.selection != (timeline.Span{}) {
		t.Fatalf("Escape on the waveform did not clear the selection: %+v", a.selection)
	}
}

func TestKeyboardFocusStartsAtTopbar(t *testing.T) {
	item := &asset{name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second}, history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: 5 * timeline.Second}, Keep: true}}}}
	a := &app{opts: defaultFilterOptions(), assets: []*asset{item}, selected: item}
	view := ui.NewTester(a.view, 1180, 790)
	view.Frame()
	want := []string{"打开项目", "保存项目", "命令面板", "过滤设置", "导出当前素材", "从列表移除"}
	for i, name := range want {
		view.Key(0, ui.KeyTab)
		if !view.Focused(name) {
			t.Fatalf("tab %d focused another control, want %q", i+1, name)
		}
	}
}

func TestCaptureVoiceWaveform(t *testing.T) {
	source := os.Getenv("SILENCECUT_TEST_VOICE")
	folder := os.Getenv("SILENCECUT_TEST_CAPTURE")
	if source == "" || folder == "" {
		t.Skip("optional real-media capture")
	}
	info, peaks, err := media.Waveform(context.Background(), source, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	level := timeline.AutomaticThreshold(peaks)
	settings := timeline.Settings{Threshold: level, Before: 250_000, After: 250_000}
	clips, err := media.Detect(context.Background(), source, settings, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	item := &asset{
		name: filepath.Base(source), info: info, peaks: peaks, waveform: timeline.BuildWaveform(peaks),
		history: timeline.History{Clips: clips}, automatic: level, settings: settings,
	}
	p, err := openAudioPreview(source, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	a := &app{assets: []*asset{item}, selected: item, previewState: previewState{player: p}, timelineState: timelineState{position: 17 * timeline.Second}, opts: filterOptions{preset: "慢"}}
	view := ui.NewTester(a.view, 1180, 790)
	if len(clips) < 3 || info.Duration < 300*timeline.Second {
		t.Fatalf("expected a long recording with detected pauses, got %+v in %d µs at %.1f dB", clips, info.Duration, level)
	}
	f, err := os.Create(filepath.Join(folder, "five-minute-waveform.png"))
	if err != nil {
		t.Fatal(err)
	}
	err = png.Encode(f, view.Image())
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("capture: %v %v", err, closeErr)
	}
}

func TestPendingWaveformIsReadOnly(t *testing.T) {
	for _, size := range [][2]int{{930, 690}, {1180, 790}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			peaks := make([]timeline.Peak, 30*48000/timeline.PeakSamples)
			for i := range peaks {
				peak := int16(500 + 3500*math.Abs(math.Sin(float64(i)/31)*math.Cos(float64(i)/83)))
				peaks[i] = timeline.Peak{Min: -peak, Max: peak}
			}
			info := media.Info{Duration: 90 * timeline.Second, Rate: 48000, Channels: 2, Video: true}
			item := &asset{name: "录制.mp4", path: "recording.mp4", analyzing: true}
			a := &app{assets: []*asset{item}, selected: item, jobState: jobState{cancel: func() {}, job: "过滤"}, opts: filterOptions{preset: "中等"}}
			view := ui.NewTester(a.view, float32(size[0]), float32(size[1]))
			if size[0] == 1180 {
				view.SetPreferences(ui.Preferences{ReduceMotion: true})
			}
			if !view.HasText("正在分析素材…") {
				t.Fatal("missing initial analysis status")
			}
			item.pendingWave = &analysisWave{info: info, wave: timeline.BuildWaveform(peaks)}
			a.progress = .5
			a.touch()
			view.Advance(revealDuration)
			wave, ok := view.Find("正在分析的音频波形")
			if !ok || wave.W <= 0 || wave.H <= 0 || wave.Y+wave.H > float32(size[1]) {
				t.Fatalf("opening waveform lies outside the editor: %v", wave)
			}
			pixel := view.Image().RGBAAt(int(wave.X+wave.W/2), int(wave.Y+wave.H/2))
			if pixel.G < 100 {
				t.Fatalf("opening waveform was not drawn at the center: %v", pixel)
			}
			view.ClickAt(ui.Point{X: wave.X + wave.W/2, Y: wave.Y + wave.H/2})
			if a.position != 0 || len(a.snapshot("").Assets[0].Clips) != 0 || a.snapshot("").Assets[0].Info.Duration != 0 {
				t.Fatal("pending waveform changed the edit or project")
			}
			if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
				saveView(t, view, filepath.Join(folder, fmt.Sprintf("analyzing-waveform-%d.png", size[0])))
			}
			item.info, item.waveform, item.pendingWave = info, item.pendingWave.wave, nil
			item.analyzing, a.cancel = false, nil
			a.selectionChanged()
			view.Frame()
			if _, ok := view.Find("音频波形和播放位置"); !ok {
				t.Fatal("the completed waveform is missing")
			}
		})
	}
}

func TestWorkspaceLayoutAndEdits(t *testing.T) {
	for _, size := range [][2]int{{930, 690}, {1120, 790}, {1180, 790}, {1600, 900}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			a := &app{opts: filterOptions{preset: "慢"}}
			applied, err := a.opts.settings(0)
			if err != nil {
				t.Fatal(err)
			}
			view := ui.NewTester(a.view, float32(size[0]), float32(size[1]))
			if !view.HasText("拖入音视频") {
				t.Fatal("empty workspace lacks its drop target")
			}
			if view.HasText("就绪") {
				t.Fatal("idle workspace still reserves a status bar")
			}
			if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
				saveView(t, view, filepath.Join(folder, fmt.Sprintf("empty-%d.png", size[0])))
			}
			item := &asset{
				path: "超长的测试素材名称用于检查列表行是否在窄窗口中正确省略.wav",
				name: "超长的测试素材名称用于检查列表行是否在窄窗口中正确省略.wav",
				info: media.Info{Duration: 5 * timeline.Second, Rate: 48000, Channels: 1}, settings: applied,
				history: timeline.History{Clips: []timeline.Clip{
					{Span: timeline.Span{Start: 0, End: 3 * timeline.Second}, Keep: true},
					{Span: timeline.Span{Start: 3 * timeline.Second, End: 5 * timeline.Second}, Keep: false},
				}},
			}
			for i := range 937 {
				level := (math.Abs(math.Sin(float64(i)/20)) + math.Abs(math.Sin(float64(i)/41))) / 2
				if i >= 565 {
					level /= 30
				}
				item.peaks = append(item.peaks, timeline.Peak{Min: -int16(level * 25000), Max: int16(level * 26000)})
			}
			item.waveform = timeline.BuildWaveform(item.peaks)
			a.assets, a.selected = []*asset{item}, item
			a.assetsChanged()
			a.selectionChanged()
			view.Frame()
			if _, open := view.Find("重新过滤"); open {
				t.Fatal("filter settings are visible by default")
			}
			for _, label := range []string{"打开项目", "保存项目", "命令面板", "导出操作", "导出当前素材", "更多导出操作", "过滤设置", "音频波形和播放位置", "移除", "撤销"} {
				r, ok := view.Find(label)
				if !ok || r.X < 0 || r.Y < 0 || r.W <= 0 || r.H <= 0 ||
					r.X+r.W > float32(size[0]) || r.Y+r.H > float32(size[1]) {
					t.Fatalf("control %q is not fully visible: %+v", label, r)
				}
			}
			if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
				saveView(t, view, filepath.Join(folder, fmt.Sprintf("workspace-%d.png", size[0])))
			}
			wave, _ := view.Find("音频波形和播放位置")
			if wave.X != sideWidth+1+workspaceInset || wave.X+wave.W != float32(size[0]-workspaceInset) {
				t.Fatalf("waveform does not span the editor column: %+v", wave)
			}
			view.ClickAt(ui.Point{X: wave.X + wave.W/4, Y: wave.Y + wave.H/2})
			if a.position < timeline.Second || a.position > 1500000 {
				t.Fatalf("waveform click sought to %d", a.position)
			}
			if err := view.Click("移除"); err != nil || len(timeline.Kept(item.history.Clips)) != 0 {
				t.Fatalf("remove clip: %v, %+v", err, item.history)
			}
			if err := view.Click("撤销"); err != nil || len(timeline.Kept(item.history.Clips)) != 1 {
				t.Fatalf("undo: %v, %+v", err, item.history)
			}
			view.SetScale(2)
			if err := view.Click("过滤设置"); err != nil {
				t.Fatal(err)
			}
			view.Advance(revealDuration + 20*time.Millisecond)
			if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
				saveView(t, view, filepath.Join(folder, fmt.Sprintf("settings-%d.png", size[0])))
			}
			if err := view.Click("自定义"); err != nil {
				t.Fatal(err)
			}
			view.Advance(revealDuration + 20*time.Millisecond)
			for _, label := range []string{"静音阈值 (dB)", "片段后留白 (秒)", "应用设置", "试听模式", "放大波形"} {
				r, ok := view.Find(label)
				if !ok || r.W <= 0 || r.H <= 0 || r.X+r.W > float32(size[0]) || r.Y+r.H > float32(size[1]) {
					t.Fatalf("control %q is not visible at 200%% DPI: %+v", label, r)
				}
			}
			if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
				saveView(t, view, filepath.Join(folder, fmt.Sprintf("pending-%d.png", size[0])))
			}
			view.Key(0, ui.KeyEscape)
			if _, open := view.Find("应用设置"); open || !view.Focused("过滤设置") {
				t.Fatal("closing settings must return focus to the trigger")
			}
			if err := view.Click("原始"); err != nil || !a.originalPreview {
				t.Fatalf("original view action: %v", err)
			}
			if err := view.Click("过滤后"); err != nil || a.originalPreview {
				t.Fatalf("filtered view action: %v", err)
			}
		})
	}
}

func saveView(t *testing.T, view *ui.Tester, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	err = png.Encode(f, view.Image())
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("capture: %v %v", err, closeErr)
	}
}

func TestTopbarClearsNativeWindowControls(t *testing.T) {
	item := &asset{name: "项目旁白.wav", info: media.Info{Duration: 5 * timeline.Second}}
	a := &app{assets: []*asset{item}, selected: item, opts: filterOptions{preset: "慢"}}
	view := ui.NewTester(a.view, 930, 690)
	exportButton := func(disabled bool) {
		t.Helper()
		group, ok := view.AccessByRole(ui.RoleGroup, "导出操作")
		button, buttonOK := view.AccessByRole(ui.RoleButton, "导出当前素材")
		if !ok || !buttonOK || group.Bounds.H != controlHeight || button.Disabled != disabled {
			t.Fatalf("export disabled=%t: group=%+v button=%+v", disabled, group, button)
		}
	}
	exportButton(true)
	item.history.Clips = []timeline.Clip{{Span: timeline.Span{End: item.info.Duration}, Keep: true}}
	a.touch()
	view.Frame()
	exportButton(false)
	a.picking = true
	a.touch()
	view.Frame()
	exportButton(true)
	a.picking = false
	for _, tc := range []struct {
		name string
		bar  ui.TitleBar
	}{
		{"windows", ui.TitleBar{Height: float32(topBarHeight), Right: 138}},
		{"macos", ui.TitleBar{Height: float32(topBarHeight), Left: 70, Bottom: 28}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view.SetTitleBar(tc.bar)
			view.Frame()
			for _, label := range []string{"打开项目", "保存项目", "命令面板", "过滤设置", "导出操作", "导出当前素材", "更多导出操作"} {
				r, ok := view.Find(label)
				if !ok || r.W <= 0 || r.H <= 0 {
					t.Fatalf("%s is not visible: %+v", label, r)
				}
				if r.X < tc.bar.Left || r.X+r.W > float32(930)-tc.bar.Right {
					t.Fatalf("%s overlaps native window controls: %+v, bar %+v", label, r, tc.bar)
				}
			}
		})
	}
}

func TestTopbarActionsStayInsidePanelColumns(t *testing.T) {
	const width, height = 1600, 900
	item := &asset{name: "项目旁白.wav", info: media.Info{Duration: 5 * timeline.Second}}
	projectPath := filepath.Join(t.TempDir(), "一个非常长的项目名称用于检查顶栏项目区不会挤过分界线.silencecut")
	a := &app{
		assets: []*asset{item}, selected: item, projectState: projectState{projectPath: projectPath, projectDirty: true},
		opts: filterOptions{preset: "慢"},
	}
	view := ui.NewTester(a.view, width, height)
	if view.HasText(filepath.Base(projectPath)) {
		t.Fatal("project name is still visible")
	}
	if dirty, ok := view.Find("未保存"); !ok || dirty.X+dirty.W > sideWidth {
		t.Fatalf("unsaved status crosses the material rail: %+v", dirty)
	}
	for _, label := range []string{"打开项目", "保存项目"} {
		r, ok := view.Find(label)
		if !ok || r.X < sideWidth+1 {
			t.Fatalf("%s is not fully inside the editor column: %+v", label, r)
		}
	}
	if err := view.RightClick("保存项目"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(view.Menu(), []string{"另存为…"}) {
		t.Fatalf("save menu = %q", view.Menu())
	}
	view.CloseMenu()
	settings, ok := view.Find("过滤设置")
	if !ok || settings.X < sideWidth+1 {
		t.Fatalf("filter settings button is not inside the editor column: %+v", settings)
	}
	exportCurrent, currentOK := view.AccessByRole(ui.RoleButton, "导出当前素材")
	exportMore, moreOK := view.AccessByRole(ui.RoleMenuButton, "更多导出操作")
	exportGroup, groupOK := view.AccessByRole(ui.RoleGroup, "导出操作")
	current, more := exportCurrent.Bounds, exportMore.Bounds
	if !currentOK || !moreOK || !groupOK || exportGroup.Bounds.X != settings.X+settings.W+8 ||
		exportGroup.Bounds.X+exportGroup.Bounds.W != width-workspaceInset || exportGroup.Bounds.H != controlHeight ||
		current.X != exportGroup.Bounds.X+1 || current.Y != exportGroup.Bounds.Y+1 || current.H != controlHeight-2 ||
		more.X != current.X+current.W+1 || more.X+more.W != exportGroup.Bounds.X+exportGroup.Bounds.W-1 {
		t.Fatalf("export control is not aligned at the right of the toolbar: group=%+v current=%+v more=%+v", exportGroup.Bounds, current, more)
	}
	a.projectPath = ""
	view.Frame()
	if view.HasText("未命名项目") {
		t.Fatal("untitled project name is still visible")
	}
}

func TestEmptyTopbarOmitsAppName(t *testing.T) {
	a := &app{opts: filterOptions{preset: "慢"}}
	view := ui.NewTester(a.view, 1180, 790)
	for _, removed := range []string{title, "专注模式", "导出切片"} {
		if view.HasText(removed) {
			t.Fatalf("removed topbar item %q is still visible", removed)
		}
	}
	save, ok := view.AccessByRole(ui.RoleButton, "保存项目")
	if !ok || !strings.Contains(save.Description, "另存为") || !strings.Contains(save.Description, "Shift+S") {
		t.Fatalf("save-as shortcut is not exposed: %+v", save)
	}
}

func TestSettingsPendingActionKeepsLayout(t *testing.T) {
	settings, err := (filterOptions{preset: "慢"}).settings(-40)
	if err != nil {
		t.Fatal(err)
	}
	item := &asset{
		name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second}, automatic: -40, settings: settings,
		history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: 5 * timeline.Second}, Keep: true}}},
	}
	a := &app{assets: []*asset{item}, selected: item, opts: filterOptions{preset: "慢"}}
	view := ui.NewTester(a.view, 1180, 790)
	if err := view.Click("过滤设置"); err != nil {
		t.Fatal(err)
	}
	view.Advance(revealDuration + 20*time.Millisecond)
	before, ok := view.Find("重新过滤")
	if !ok {
		t.Fatal("rerun action is missing")
	}
	if err := view.Click("快"); err != nil {
		t.Fatal(err)
	}
	after, ok := view.Find("应用设置")
	if !ok {
		t.Fatal("pending settings must be reflected by the action")
	}
	if before != after {
		t.Fatalf("pending state moved the action: before %+v after %+v", before, after)
	}
	if view.HasText("设置待应用") {
		t.Fatal("pending state must not insert a separate layout row")
	}
	if view.HasText("切片仅导出保留段") {
		t.Fatal("clip export option must stay removed")
	}
}

type dragPreview struct {
	playing bool
	seeks   []int64
}

func (p *dragPreview) Playing() bool { return p.playing }
func (p *dragPreview) Play()         { p.playing = true }
func (p *dragPreview) Pause()        { p.playing = false }
func (p *dragPreview) Close()        {}
func (p *dragPreview) Position() time.Duration {
	return time.Duration(p.seeks[len(p.seeks)-1]) * time.Microsecond
}
func (p *dragPreview) Seek(at time.Duration) { p.seeks = append(p.seeks, at.Microseconds()) }

func TestPlayheadAndBoundaryGestures(t *testing.T) {
	const second = timeline.Second
	item := &asset{info: media.Info{Duration: 30 * second}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{Start: 0, End: 10 * second}, Keep: true},
		{Span: timeline.Span{Start: 10 * second, End: 15 * second}},
		{Span: timeline.Span{Start: 15 * second, End: 30 * second}, Keep: true},
	}}}
	p := &dragPreview{seeks: []int64{10 * second}}
	selection := timeline.Span{Start: 7 * second, End: 8 * second}
	a := &app{selected: item, previewState: previewState{player: p}, timelineState: timelineState{position: 10 * second, selection: selection, viewStart: 5 * second, viewLength: 15 * second}}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	x := func(s float32) float32 { return wave.X + wave.W*(s-5)/15 }
	near := func(at, expected int64) bool { return at >= expected-2 && at <= expected+2 }
	body, ruler, handle := wave.Y+wave.H/2, wave.Y+3, wave.Y+rulerHeight+4
	view.MoveTo(ui.Point{X: x(10) + 5, Y: body})
	if view.Cursor() != style.CursorGrab {
		t.Fatalf("line cursor = %v", view.Cursor())
	}
	view.MoveTo(ui.Point{X: x(10), Y: handle})
	if view.Cursor() != style.CursorResizeEW {
		t.Fatalf("overlapping boundary cursor = %v", view.Cursor())
	}
	view.MoveTo(ui.Point{X: x(10) + 3, Y: ruler})
	if view.Cursor() != style.CursorGrab {
		t.Fatalf("ruler handle cursor = %v", view.Cursor())
	}
	p.Play()
	view.PressButton(ui.Point{X: x(10) + 3, Y: ruler}, 0, 1)
	if p.Playing() || a.position != 10*second || a.selection != selection || a.waveDrag.kind != wavePlayhead {
		t.Fatalf("press moved the playhead, lost selection or failed to pause: %+v", a.waveDrag)
	}
	view.MoveTo(ui.Point{X: x(11) + 3, Y: handle})
	view.MoveTo(ui.Point{X: x(12) + 3, Y: body})
	if len(p.seeks) != 2 || !near(a.position, 12*second) {
		t.Fatalf("move was not immediate or preview was not throttled: position=%d seeks=%v", a.position, p.seeks)
	}
	view.Advance(33 * time.Millisecond)
	view.MoveTo(ui.Point{X: x(13) + 3, Y: body})
	if len(p.seeks) != 3 {
		t.Fatalf("preview did not seek after 33 ms: %v", p.seeks)
	}
	view.ReleaseButton(ui.Point{X: x(14) + 3, Y: body}, 0)
	if !near(a.position, 14*second) || p.seeks[len(p.seeks)-1] != a.position || p.Playing() || a.selection != selection || item.history.CanUndo() {
		t.Fatalf("playhead release: position=%d seeks=%v selection=%v", a.position, p.seeks, a.selection)
	}
	view.PressButton(ui.Point{X: x(14), Y: body}, 0, 1)
	view.MoveTo(ui.Point{X: wave.X - 20, Y: wave.Y - 40})
	if a.position != a.viewStart {
		t.Fatalf("left clamp = %d, view %d", a.position, a.viewStart)
	}
	view.MoveTo(ui.Point{X: wave.X + wave.W + 20, Y: wave.Y - 40})
	if a.position != a.viewStart+a.detailLength(item.info.Duration) {
		t.Fatalf("right clamp = %d, view %d", a.position, a.viewStart)
	}
	view.Key(0, ui.KeyEscape)
	view.MoveTo(ui.Point{X: x(17), Y: body})
	view.ReleaseButton(ui.Point{X: x(17), Y: body}, 0)
	if !near(a.position, 14*second) || a.selection != selection || p.seeks[len(p.seeks)-1] != a.position {
		t.Fatalf("Escape did not restore playhead: position=%d selection=%v", a.position, a.selection)
	}
	view.PressButton(ui.Point{X: x(14), Y: body}, 0, 1)
	view.ReleaseButton(ui.Point{X: wave.X + wave.W + 20, Y: body}, 0)
	if a.position != 20*second || p.seeks[len(p.seeks)-1] != a.position {
		t.Fatalf("release outside: position=%d seeks=%v", a.position, p.seeks)
	}
	view.ClickAt(ui.Point{X: x(10), Y: body})
	view.PressButton(ui.Point{X: x(10), Y: handle}, 0, 1)
	revision := a.ui.timelineRev.Peek()
	view.MoveTo(ui.Point{X: x(11), Y: handle})
	if item.history.CanUndo() || !near(a.waveDrag.end, 11*second) {
		t.Fatal("boundary move must preview without editing")
	}
	if a.ui.timelineRev.Peek() == revision {
		t.Fatal("boundary preview did not repaint the retained waveform")
	}
	view.ReleaseButton(ui.Point{X: x(12), Y: handle}, 0)
	if !near(item.history.Clips[0].End, 12*second) {
		t.Fatalf("boundary release = %d", item.history.Clips[0].End)
	}
	a.history(false)
	if item.history.Clips[0].End != 10*second || item.history.CanUndo() {
		t.Fatal("boundary release must create one undo step")
	}
	a.selection = selection
	view.PressButton(ui.Point{X: x(16), Y: body}, 0, 1)
	view.MoveTo(ui.Point{X: x(17), Y: body})
	if draft := a.waveDrag.draft; !near(draft.Start, 16*second) || !near(draft.End, 17*second) || a.selection != selection {
		t.Fatalf("blank area did not preview a selection: draft=%v committed=%v", draft, a.selection)
	}
	view.Key(0, ui.KeyEscape)
	view.ReleaseButton(ui.Point{X: x(17), Y: body}, 0)
	if a.selection != selection || !near(a.position, 12*second) {
		t.Fatal("Escape did not restore the prior selection and position")
	}
	view.PressButton(ui.Point{X: x(10), Y: handle}, 0, 1)
	view.MoveTo(ui.Point{X: x(11), Y: handle})
	view.Key(0, ui.KeyEscape)
	view.ReleaseButton(ui.Point{X: x(11), Y: handle}, 0)
	if item.history.CanUndo() || item.history.Clips[0].End != 10*second || a.selection != selection {
		t.Fatal("Escape committed a boundary edit or changed the selection")
	}

	item.info.Video = true
	view.Frame()
	if err := view.Click("播放"); err != nil || !p.Playing() || a.position != 15*second ||
		p.seeks[len(p.seeks)-1] != 15*second {
		t.Fatalf("filtered playback did not map the cut: %v, cursor %d, seeks %v", err, a.position, p.seeks)
	}
	a.stopPlayback()
}

func TestPlayheadDragPansTimelineAtEdges(t *testing.T) {
	const second = timeline.Second
	duration := int64(120) * second
	item := &asset{info: media.Info{Duration: duration}}
	a := &app{selected: item, timelineState: timelineState{position: 35 * second, viewStart: 20 * second, viewLength: 30 * second}}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	body := wave.Y + wave.H/2
	screenX := func(at int64) float32 {
		return wave.X + wave.W*float32(float64(at-a.viewStart)/float64(a.detailLength(duration)))
	}

	view.PressButton(ui.Point{X: screenX(35 * second), Y: body}, 0, 1)
	view.MoveTo(ui.Point{X: wave.X + wave.W + 16, Y: body})
	view.Advance(400 * time.Millisecond)
	if a.viewStart <= 20*second {
		t.Fatalf("right-edge drag did not advance the timeline: %d µs", a.viewStart)
	}
	if a.position < a.viewStart+a.detailLength(duration)-second {
		t.Fatalf("playhead did not stay at the advancing right edge: view %d, position %d", a.viewStart, a.position)
	}
	view.ReleaseButton(ui.Point{X: wave.X + wave.W + 16, Y: body}, 0)

	a.viewStart, a.position = 60*second, 75*second
	view.Frame()
	view.PressButton(ui.Point{X: screenX(75 * second), Y: body}, 0, 1)
	view.MoveTo(ui.Point{X: wave.X - 16, Y: body})
	view.Advance(400 * time.Millisecond)
	if a.viewStart >= 60*second {
		t.Fatalf("left-edge drag did not rewind the timeline: %d µs", a.viewStart)
	}
	if a.position > a.viewStart+second {
		t.Fatalf("playhead did not stay at the advancing left edge: view %d, position %d", a.viewStart, a.position)
	}
	view.Key(0, ui.KeyEscape)
	view.ReleaseButton(ui.Point{X: wave.X - 16, Y: body}, 0)
	if a.viewStart != 60*second || a.position != 75*second {
		t.Fatalf("Escape did not restore the drag start: view %d, position %d", a.viewStart, a.position)
	}
}

func TestWaveSelectionManipulation(t *testing.T) {
	const s = timeline.Second
	item := &asset{info: media.Info{Duration: 30 * s}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{End: 10 * s}, Keep: true},
		{Span: timeline.Span{Start: 10 * s, End: 30 * s}},
	}}}
	p := &dragPreview{seeks: []int64{10 * s}}
	a := &app{selected: item, previewState: previewState{player: p}, timelineState: timelineState{position: 10 * s}}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	x := func(at float32) float32 { return wave.X + wave.W*at/30 }
	body, ruler, boundary := wave.Y+wave.H/2, wave.Y+3, wave.Y+rulerHeight+4
	assertSpan := func(got timeline.Span, start, end int64) {
		t.Helper()
		if math.Abs(float64(got.Start-start)) > 5 || math.Abs(float64(got.End-end)) > 5 {
			t.Fatalf("selection = %+v, want [%d, %d)", got, start, end)
		}
	}
	drag := func(from, to, y float32) {
		view.PressButton(ui.Point{X: x(from), Y: y}, 0, 1)
		view.ReleaseButton(ui.Point{X: x(to), Y: y}, 0)
	}

	view.PressButton(ui.Point{X: x(20), Y: body}, 0, 1)
	view.MoveTo(ui.Point{X: x(16), Y: body})
	assertSpan(a.waveDrag.draft, 16*s, 20*s)
	assertSpan(a.selection, 0, 0)
	if a.position != 10*s || len(p.seeks) != 1 {
		t.Fatalf("selection preview moved or sought the playhead: %d %v", a.position, p.seeks)
	}
	view.ReleaseButton(ui.Point{X: x(15), Y: body}, 0)
	assertSpan(a.selection, 15*s, 20*s)
	drag(15, 12, body)
	drag(20, 22, body)
	assertSpan(a.selection, 12*s, 22*s)
	drag(16, 24, body)
	assertSpan(a.selection, 20*s, 30*s)
	view.PressButton(ui.Point{X: x(25), Y: body}, 0, 1)
	view.ReleaseButton(ui.Point{X: wave.X - wave.W, Y: body}, 0)
	assertSpan(a.selection, 0, 10*s)
	if a.position != 10*s || len(p.seeks) != 1 || item.history.CanUndo() {
		t.Fatalf("selection changed playback or history: %d %v", a.position, p.seeks)
	}
	view.MoveTo(ui.Point{X: x(10), Y: body})
	if view.Cursor() != style.CursorResizeEW {
		t.Fatalf("selection end overlapping playhead: %v", view.Cursor())
	}
	view.PressButton(ui.Point{X: x(10), Y: boundary}, 0, 1)
	if a.waveDrag.kind != waveBoundary {
		t.Fatalf("clip trim lane lost to selection end: %v", a.waveDrag.kind)
	}
	view.CancelPress()

	view.PressButton(ui.Point{X: x(5), Y: body}, 0, 1)
	view.ReleaseButton(ui.Point{X: x(5) + 1, Y: body}, 0)
	assertSpan(a.selection, 0, 10*s)
	if a.position <= 5*s || a.position >= 5*s+100_000 {
		t.Fatalf("small movement did not click at release position: %d", a.position)
	}
	view.ClickAt(ui.Point{X: x(12), Y: ruler})
	assertSpan(a.selection, 0, 10*s)
	if math.Abs(float64(a.position-12*s)) > 5 {
		t.Fatalf("ruler did not locate: %d", a.position)
	}
	view.Key(0, ui.KeyEscape)
	assertSpan(a.selection, 0, 0)

	drag(14, 20, body)
	assertSpan(a.selection, 14*s, 20*s)
	drag(14, 22, body)
	if a.selection.End-a.selection.Start != 1 {
		t.Fatalf("resize crossed the fixed endpoint: %+v", a.selection)
	}
	view.PressButton(ui.Point{X: x(20) - 2, Y: body}, 0, 1)
	if a.waveDrag.kind != waveSelectStart {
		t.Fatalf("start grip of a short selection is unreachable: %v", a.waveDrag.kind)
	}
	view.ReleaseButton(ui.Point{X: x(17), Y: body}, 0)
	if a.selection.Start < 17*s || a.selection.Start > 17*s+200_000 {
		t.Fatalf("short selection could not be resized: %+v", a.selection)
	}
	selected := a.selection
	view.PressButton(ui.Point{X: x(20), Y: body}, 0, 1)
	view.MoveTo(ui.Point{X: x(24), Y: body})
	if export, ok := a.timelineSelection(item); !ok || export != selected {
		t.Fatalf("export saw an unfinished resize: %+v", export)
	}
	view.ReleaseButton(ui.Point{X: x(25), Y: body}, 0)
	span, ok := a.timelineSelection(item)
	if !ok || span.Start != selected.Start || math.Abs(float64(span.End-25*s)) > 5 {
		t.Fatalf("export did not see the final resize: %+v", span)
	}
	if err := view.Click("保留"); err != nil || len(item.history.Clips) != 4 ||
		item.history.Clips[2].Span != span || !item.history.Clips[2].Keep {
		t.Fatalf("keep did not apply the adjusted range: %v %+v", err, item.history.Clips)
	}
	view.ClickAt(ui.Point{X: x(28), Y: body})
	assertSpan(a.selection, 0, 0)
}

func TestPreviewControlsRefreshRetainedView(t *testing.T) {
	item := &asset{
		info: media.Info{Duration: 5 * timeline.Second, Video: true},
		history: timeline.History{Clips: []timeline.Clip{
			{Span: timeline.Span{End: 5 * timeline.Second}, Keep: true},
		}},
	}
	p := &dragPreview{seeks: []int64{2 * timeline.Second}}
	a := &app{selected: item, previewState: previewState{player: p}, timelineState: timelineState{position: 2 * timeline.Second}}
	view := ui.NewTester(a.view, 1180, 790)
	if err := view.Click("播放"); err != nil {
		t.Fatal(err)
	}
	if !p.Playing() || a.ui.previewTimer == nil {
		t.Fatal("starting playback did not schedule retained view updates")
	}
	if err := view.Click("停止"); err != nil {
		t.Fatal(err)
	}
	if p.Playing() || a.position != 0 || a.ui.position.Peek() != 0 {
		t.Fatalf("stopping playback left playing=%t, position=%d, shown=%d", p.Playing(), a.position, a.ui.position.Peek())
	}
}

func TestWaveSelectionEdgePanAndOverview(t *testing.T) {
	const s = timeline.Second
	item := &asset{info: media.Info{Duration: 120 * s}}
	selection := timeline.Span{Start: 25 * s, End: 30 * s}
	a := &app{selected: item, timelineState: timelineState{position: 33 * s, selection: selection, viewStart: 20 * s, viewLength: 30 * s}}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	y := wave.Y + wave.H/2
	view.PressButton(ui.Point{X: wave.X + wave.W/3, Y: y}, 0, 1)
	view.MoveTo(ui.Point{X: wave.X + wave.W + 10, Y: y})
	view.Advance(400 * time.Millisecond)
	if a.viewStart <= 20*s || a.waveDrag.draft.End <= 50*s {
		t.Fatalf("selection end did not follow the panning edge: %d %+v", a.viewStart, a.waveDrag.draft)
	}
	view.CancelPress()
	if a.viewStart != 20*s || a.position != 33*s || a.selection != selection {
		t.Fatalf("system cancel did not restore the timeline: %d %d %+v", a.viewStart, a.position, a.selection)
	}
	overview, _ := view.Find("全局波形")
	x := func(at float32) float32 { return overview.X + overview.W*at/120 }
	y = overview.Y + overview.H/2
	view.PressButton(ui.Point{X: x(80), Y: y}, 0, 1)
	view.ReleaseButton(ui.Point{X: x(90), Y: y}, 0)
	if math.Abs(float64(a.viewStart-75*s)) > 20 || a.position != 33*s || a.selection != selection {
		t.Fatalf("overview drag unexpectedly sought or cleared selection: %d %d %+v", a.viewStart, a.position, a.selection)
	}
	view.PressButton(ui.Point{X: x(90), Y: y}, 0, 1)
	view.MoveTo(ui.Point{X: x(105), Y: y})
	view.Key(0, ui.KeyEscape)
	view.ReleaseButton(ui.Point{X: x(105), Y: y}, 0)
	if math.Abs(float64(a.viewStart-75*s)) > 20 || a.position != 33*s {
		t.Fatalf("overview Escape did not restore the viewport: %d %d", a.viewStart, a.position)
	}
	view.ClickAt(ui.Point{X: x(40), Y: y})
	if math.Abs(float64(a.position-40*s)) > 20 || math.Abs(float64(a.viewStart-25*s)) > 20 || a.selection != selection {
		t.Fatalf("overview click did not center without clearing selection: %d %d %+v", a.position, a.viewStart, a.selection)
	}
}

func TestKeyboardBoundaryNudging(t *testing.T) {
	const second = timeline.Second
	item := &asset{info: media.Info{Duration: 30 * second}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{Start: 0, End: 10 * second}, Keep: true},
		{Span: timeline.Span{Start: 10 * second, End: 15 * second}},
		{Span: timeline.Span{Start: 15 * second, End: 30 * second}, Keep: true},
	}}}
	a := &app{selected: item, timelineState: timelineState{position: 12 * second, viewStart: 5 * second, viewLength: 15 * second}}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	x := func(s float32) float32 { return wave.X + wave.W*(s-5)/15 }
	view.ClickAt(ui.Point{X: x(12), Y: wave.Y + wave.H/2})

	view.Key(ui.Alt, ui.KeyRight)
	if item.history.Clips[0].End != 10*second+boundaryNudge || a.position != 10*second+boundaryNudge {
		t.Fatalf("start boundary nudge = %+v at %d", item.history.Clips[:2], a.position)
	}
	view.Key(ui.Alt|ui.Shift, ui.KeyLeft)
	if item.history.Clips[1].End != 15*second-boundaryNudge {
		t.Fatalf("end boundary nudge = %+v", item.history.Clips[:3])
	}
	a.history(false)
	if item.history.Clips[1].End != 15*second {
		t.Fatalf("keyboard boundary edit was not undoable: %+v", item.history.Clips[:3])
	}
}

func TestSettingsDraftAndRefilterConfirmation(t *testing.T) {
	clips := []timeline.Clip{{Span: timeline.Span{End: 5 * timeline.Second}, Keep: true}}
	first := &asset{name: "第一段.wav", path: "first", info: media.Info{Duration: 5 * timeline.Second}, filtered: clips,
		history: timeline.History{Clips: clips}}
	second := &asset{name: "第二段.wav", path: "second", filtered: clips, history: timeline.History{Clips: clips}}
	a := &app{assets: []*asset{first, second}, selected: first, timelineState: timelineState{position: 700_000, viewLength: 2 * timeline.Second,
		selection: timeline.Span{Start: 1, End: 900_000}}, opts: filterOptions{preset: "自定义", level: "-40", before: "错", after: "0.1"}}
	view := ui.NewTesterWith(a.view, 930, 690, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	click := func(label string) {
		t.Helper()
		if err := view.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	click("过滤设置")
	click("应用设置")
	if !view.HasText("请输入 0 到 10 秒") || view.HasText("请输入 −70 到 20 dB") {
		t.Fatal("expected only the invalid field's message")
	}
	selection := a.selection
	for _, width := range []int{1600, 930} {
		view.Resize(float32(width), 690)
		if _, ok := view.Find("应用设置"); !ok || !a.ui.settingsOpen.Peek() || !view.HasText("请输入 0 到 10 秒") ||
			a.opts.before != "错" || a.position != 700_000 || a.selection != selection || a.viewLength != 2*timeline.Second {
			t.Fatalf("resizing to %d changed the settings popup, draft, or editor state", width)
		}
	}
	a.opts.before = "0.2"
	first.history.Edit(timeline.Span{End: timeline.Second}, false)
	view.Frame()
	click("应用到全部")
	if !view.HasText("重新过滤会覆盖 1 个素材的手工编辑。") || len(a.refilter) != 2 {
		t.Fatalf("incorrect scope for confirmation: %d affected, %d requested", a.refilterCount, len(a.refilter))
	}
	view.Key(0, ui.KeyEscape)
	if len(a.refilter) != 0 || slices.Equal(first.history.Clips, clips) || !slices.Equal(second.history.Clips, clips) {
		t.Fatal("dismissing confirmation did not preserve edits")
	}
}

func TestInvalidImportSettingsOpensPopover(t *testing.T) {
	a := &app{opts: filterOptions{preset: "自定义", before: "0.10", after: "0.10"}}
	view := ui.NewTester(a.view, 1180, 790)
	a.add([]string{"sample.wav"})
	view.Frame()
	if len(a.assets) != 0 || !view.HasText("请输入 −70 到 20 dB") ||
		!view.HasText("请修正过滤设置 · 请输入 −70 到 20 dB") {
		t.Fatal("invalid settings must be visible after a rejected import")
	}
}

func TestProjectSourceRowsAndResume(t *testing.T) {
	first := &asset{path: "same.wav", name: "same.wav"}
	second := &asset{path: first.path, name: first.name, offline: true, pendingLoad: true}
	a := &app{assets: []*asset{first, second}, selected: first, opts: filterOptions{preset: "中等"}}
	view := ui.NewTester(a.view, 1180, 790)
	if !view.HasText("继续读取素材") {
		t.Fatal("resume must be visible with a loaded source selected")
	}
	a.selectAsset(second)
	view.Frame()
	if view.HasText("重新定位…") {
		t.Fatal("a pending source should keep its original path when resumed")
	}
	second.pendingLoad = false
	a.selectionChanged()
	a.touch()
	view.Frame()
	if view.HasText("继续读取素材") || !view.HasText("重新定位…") {
		t.Fatal("a checked, offline source should offer relinking")
	}
}

func TestBatchStatusAndPublishedFolder(t *testing.T) {
	item := &asset{name: "失败.wav", info: media.Info{Duration: 5 * timeline.Second},
		history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: 5 * timeline.Second}, Keep: true}}}}
	a := &app{jobState: jobState{outputDir: t.TempDir()}, assets: []*asset{item}, selected: item}
	view := ui.NewTester(a.view, 1180, 790)
	if view.HasText("打开导出文件夹") {
		t.Fatal("choosing a folder must not count as writing files")
	}
	ctx := a.begin("导出")
	view.Frame()
	if !view.HasText("正在导出") {
		t.Fatal("missing running export status")
	}
	if err := view.Click("取消"); err != nil || ctx.Err() != context.Canceled || !view.HasText("正在取消导出") {
		t.Fatalf("missing canceling status: %v, %v", err, ctx.Err())
	}
	item.exportIssue = "文件丢失"
	a.end(batchStatus("导出", "已导出 0 个文件", 0, 1, "可查看错误详情", false))
	view.Frame()
	if !view.HasText("导出失败 · 已导出 0 个文件 · 1 个素材失败 · 可查看错误详情") ||
		!view.HasText("导出失败 · 文件丢失") || view.HasText("打开导出文件夹") ||
		!view.HasText("查看错误详情") {
		t.Fatal("failed export did not show the failure or exposed the folder prematurely")
	}
	a.publishedDir = a.outputDir
	item.exportIssue = ""
	a.status = batchStatus("导出", "已导出 1 个文件", 1, 1, "可查看错误详情", false)
	a.touch()
	view.Frame()
	if !view.HasText("导出部分成功 · 已导出 1 个文件 · 1 个素材失败 · 可查看错误详情") || !view.HasText("打开导出文件夹") {
		t.Fatal("partial export did not expose the result status and folder")
	}
}

func TestAssetErrorReport(t *testing.T) {
	a := &app{assets: []*asset{
		{name: "待读取.wav", issue: "待读取素材", pendingLoad: true},
		{name: "失败.wav", issue: "解码失败", exportIssue: "目标目录不可写"},
	}}
	count, detail := a.errorReport()
	if count != 1 || !strings.Contains(detail, "失败.wav") ||
		!strings.Contains(detail, "处理失败 · 解码失败") ||
		!strings.Contains(detail, "导出失败 · 目标目录不可写") ||
		strings.Contains(detail, "待读取.wav") || a.errorCount() != count {
		t.Fatalf("error report = %d\n%s", count, detail)
	}
}

func TestErrorDetailsStayVisibleAtMinimumSize(t *testing.T) {
	item := &asset{name: "失败.wav", exportIssue: "目标目录不可写"}
	a := &app{
		assets: []*asset{item}, selected: item, opts: filterOptions{preset: "中等"},
		jobState: jobState{status: "导出失败 · 已导出 0 个文件 · 1 个素材失败 · 可查看错误详情", publishedDir: t.TempDir()},
	}
	view := ui.NewTester(a.view, 930, 690)
	for _, label := range []string{"查看错误详情", "打开导出文件夹"} {
		r, ok := view.Find(label)
		if !ok || r.X < 0 || r.X+r.W > 930 || r.Y < 0 || r.Y+r.H > 690 {
			t.Fatalf("%q is outside the minimum window: %+v", label, r)
		}
	}
}

func TestOriginalVideoPreviewError(t *testing.T) {
	item := &asset{info: media.Info{Duration: 2 * timeline.Second, Video: true}}
	a := &app{
		assets: []*asset{item}, selected: item, opts: filterOptions{preset: "慢"},
		previewState: previewState{previewIssue: "无法播放原片"},
	}
	view := ui.NewTester(a.view, 930, 690)
	if !view.HasText("无法播放原片") {
		t.Fatal("source video failure has no feedback")
	}
	if _, ok := view.Find("重试预览"); !ok {
		t.Fatal("source video failure has no retry action")
	}
}

func TestAssetContextMenus(t *testing.T) {
	first := &asset{path: "first.wav", name: "第一段.wav"}
	second := &asset{path: "second.wav", name: "第二段.wav"}
	a := &app{assets: []*asset{first, second}, selected: second, opts: filterOptions{preset: "中等"}}
	view := ui.NewTester(a.view, 1180, 790)
	want := []string{"在文件夹中显示", "复制路径", "-", "重新过滤", "-", "从列表移除"}

	if err := view.RightClick(first.name); err != nil {
		t.Fatal(err)
	}
	if a.selected != first || !slices.Equal(view.Menu(), want) {
		t.Fatalf("right-click selected %v and opened %q, want %q", a.selected, view.Menu(), want)
	}
	view.CloseMenu()

	if err := view.Click(second.name); err != nil || a.selected != second {
		t.Fatalf("select second row: %v, selected %v", err, a.selected)
	}
	view.Key(0, ui.KeyContextMenu)
	if !slices.Equal(view.Menu(), want) {
		t.Fatalf("menu key opened %q, want %q", view.Menu(), want)
	}
	view.CloseMenu()

	if err := view.Click(first.name); err != nil {
		t.Fatal(err)
	}
	view.Key(ui.Shift, ui.KeyF10)
	if !slices.Equal(view.Menu(), want) {
		t.Fatalf("Shift+F10 opened %q, want %q", view.Menu(), want)
	}
	if err := view.ChooseMenuItem("从列表移除"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.assets, []*asset{second}) {
		t.Fatalf("the first row's menu removed %v", a.assets)
	}
}

func TestAssetContextMenuStates(t *testing.T) {
	checkDisabled := func(t *testing.T, view *ui.Tester, label string) {
		t.Helper()
		if err := view.ChooseMenuItem(label); err == nil || !strings.Contains(err.Error(), "disabled") {
			t.Fatalf("%q: %v, want disabled", label, err)
		}
	}

	t.Run("busy loaded", func(t *testing.T) {
		item := &asset{path: "busy.wav", name: "忙碌.wav"}
		a := &app{assets: []*asset{item}, selected: item, jobState: jobState{picking: true}, opts: filterOptions{preset: "中等"}}
		view := ui.NewTester(a.view, 1180, 790)
		if err := view.RightClick(item.name); err != nil {
			t.Fatal(err)
		}
		checkDisabled(t, view, "重新过滤")
		checkDisabled(t, view, "从列表移除")
		view.CloseMenu()
	})

	t.Run("offline", func(t *testing.T) {
		item := &asset{path: "offline.wav", name: "离线.wav", offline: true}
		a := &app{assets: []*asset{item}, selected: item, opts: filterOptions{preset: "中等"}}
		view := ui.NewTester(a.view, 1180, 790)
		if err := view.RightClick(item.name); err != nil {
			t.Fatal(err)
		}
		want := []string{"重新定位…", "-", "从列表移除"}
		if !slices.Equal(view.Menu(), want) {
			t.Fatalf("offline menu = %q, want %q", view.Menu(), want)
		}
		view.CloseMenu()

		a.picking = true
		if err := view.RightClick(item.name); err != nil {
			t.Fatal(err)
		}
		checkDisabled(t, view, "重新定位…")
		checkDisabled(t, view, "从列表移除")
		view.CloseMenu()
	})

	t.Run("pending", func(t *testing.T) {
		item := &asset{path: "pending.wav", name: "待读取.wav", offline: true, pendingLoad: true}
		a := &app{assets: []*asset{item}, selected: item, opts: filterOptions{preset: "中等"}}
		view := ui.NewTester(a.view, 1180, 790)
		if err := view.RightClick(item.name); err != nil {
			t.Fatal(err)
		}
		want := []string{"在文件夹中显示", "复制路径", "-", "从列表移除"}
		if !slices.Equal(view.Menu(), want) {
			t.Fatalf("pending menu = %q, want %q", view.Menu(), want)
		}
	})

	t.Run("error details", func(t *testing.T) {
		item := &asset{path: "failed.wav", name: "失败.wav", exportIssue: "无法写入目标目录"}
		a := &app{assets: []*asset{item}, selected: item, opts: filterOptions{preset: "中等"}}
		view := ui.NewTester(a.view, 1180, 790)
		if err := view.RightClick(item.name); err != nil {
			t.Fatal(err)
		}
		want := []string{"在文件夹中显示", "复制路径", "查看错误详情…", "-", "重新过滤", "-", "从列表移除"}
		if !slices.Equal(view.Menu(), want) {
			t.Fatalf("error menu = %q, want %q", view.Menu(), want)
		}
	})
}

func TestWaveContextMenu(t *testing.T) {
	const second = timeline.Second
	initial := []timeline.Clip{
		{Span: timeline.Span{End: 10 * second}, Keep: true},
		{Span: timeline.Span{Start: 10 * second, End: 15 * second}},
		{Span: timeline.Span{Start: 15 * second, End: 30 * second}, Keep: true},
	}
	item := &asset{info: media.Info{Duration: 30 * second, Video: true}, history: timeline.History{Clips: slices.Clone(initial)}}
	p := &dragPreview{seeks: []int64{18 * second}}
	a := &app{selected: item, previewState: previewState{player: p}, timelineState: timelineState{position: 10 * second,
		selection: timeline.Span{Start: 7 * second, End: 8 * second}, viewStart: 5 * second, viewLength: 15 * second}}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	x := func(at float32) float32 { return wave.X + wave.W*(at-5)/15 }
	body := wave.Y + wave.H/2
	selection := a.selection

	view.RightClickAt(ui.Point{X: x(18), Y: body})
	if a.position < 18*second-40_000 || a.position > 18*second+40_000 || a.selection != selection {
		t.Fatalf("right-click moved to %d and changed selection to %v", a.position, a.selection)
	}
	wantSelected := []string{"从此处播放/暂停", "导出原始选区…", "-", "保留", "移除", "-", "撤销", "重做"}
	if !slices.Equal(view.Menu(), wantSelected) {
		t.Fatalf("selected menu = %q, want %q", view.Menu(), wantSelected)
	}
	if err := view.ChooseMenuItem("移除"); err != nil {
		t.Fatal(err)
	}
	i := clipAt(item.history.Clips, 7*second+1)
	if i >= len(item.history.Clips) || item.history.Clips[i].Keep ||
		item.history.Clips[i].Start != 7*second || item.history.Clips[i].End != 8*second {
		t.Fatalf("selection edit = %+v", item.history.Clips)
	}

	view.RightClickAt(ui.Point{X: x(18), Y: body})
	if err := view.ChooseMenuItem("撤销"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(item.history.Clips, initial) {
		t.Fatalf("undo restored %+v, want %+v", item.history.Clips, initial)
	}
	view.RightClickAt(ui.Point{X: x(18), Y: body})
	if err := view.ChooseMenuItem("重做"); err != nil {
		t.Fatal(err)
	}
	i = clipAt(item.history.Clips, 7*second+1)
	if i >= len(item.history.Clips) || item.history.Clips[i].Keep {
		t.Fatalf("redo = %+v", item.history.Clips)
	}
	view.RightClickAt(ui.Point{X: x(18), Y: body})
	if err := view.ChooseMenuItem("撤销"); err != nil {
		t.Fatal(err)
	}

	a.selection = timeline.Span{}
	a.paintTimeline()
	view.RightClickAt(ui.Point{X: x(18), Y: body})
	wantCurrent := []string{"从此处播放/暂停", "-", "保留", "移除", "-", "撤销", "重做"}
	if !slices.Equal(view.Menu(), wantCurrent) {
		t.Fatalf("current-clip menu = %q, want %q", view.Menu(), wantCurrent)
	}
	if err := view.ChooseMenuItem("从此处播放/暂停"); err != nil || !p.Playing() {
		t.Fatalf("play from menu: %v, playing %t", err, p.Playing())
	}
	view.RightClickAt(ui.Point{X: x(18), Y: body})
	if err := view.ChooseMenuItem("从此处播放/暂停"); err != nil || p.Playing() {
		t.Fatalf("pause from menu: %v, playing %t", err, p.Playing())
	}
	view.RightClickAt(ui.Point{X: x(18), Y: body})
	if err := view.ChooseMenuItem("移除"); err != nil {
		t.Fatal(err)
	}
	i = clipAt(item.history.Clips, 18*second)
	if i >= len(item.history.Clips) || item.history.Clips[i].Keep {
		t.Fatalf("current clip edit = %+v", item.history.Clips)
	}
	view.RightClickAt(ui.Point{X: x(18), Y: body})
	if err := view.ChooseMenuItem("撤销"); err != nil {
		t.Fatal(err)
	}

	view.ClickAt(ui.Point{X: x(17), Y: body})
	afterClick := a.position
	view.Key(ui.Shift, ui.KeyF10)
	if a.position != afterClick || !slices.Equal(view.Menu(), wantCurrent) {
		t.Fatalf("keyboard menu moved %d to %d or opened %q", afterClick, a.position, view.Menu())
	}
	view.Key(0, ui.KeyEscape)
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.cancel = cancel
	view.Frame()
	view.RightClickAt(ui.Point{X: x(8), Y: body})
	if a.position != afterClick {
		t.Fatalf("busy right-click moved playhead from %d to %d", afterClick, a.position)
	}
}

func TestContextMenusStayOffOverviewAndEmptyWorkspace(t *testing.T) {
	empty := &app{opts: filterOptions{preset: "中等"}}
	view := ui.NewTester(empty.view, 1180, 790)
	if err := view.RightClick("拖入音视频"); err != nil {
		t.Fatal(err)
	}
	if menu := view.Menu(); menu != nil {
		t.Fatalf("empty workspace menu = %q", menu)
	}

	item := &asset{info: media.Info{Duration: 30 * timeline.Second}}
	a := &app{assets: []*asset{item}, selected: item, opts: filterOptions{preset: "中等"}}
	view = ui.NewTester(a.view, 1180, 790)
	if err := view.RightClick("全局波形"); err != nil {
		t.Fatal(err)
	}
	if menu := view.Menu(); menu != nil {
		t.Fatalf("overview menu = %q", menu)
	}
}

func TestSelectionExportAsset(t *testing.T) {
	source := selectionExportFixture(t)
	item := asset{path: source, name: filepath.Base(source)}
	info, _, err := media.Waveform(context.Background(), source, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	item.info = info
	item.file, err = os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	item.history = timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{End: timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: timeline.Second, End: 1400000}},
		{Span: timeline.Span{Start: 1400000, End: info.Duration}, Keep: true},
	}}
	dir := t.TempDir()
	a := &app{selected: &item}
	view := ui.NewTester(a.view, 1180, 790)
	wave, _ := view.Find("音频波形和播放位置")
	x := func(fraction float32) float32 { return wave.X + wave.W*fraction }
	y := wave.Y + wave.H/2
	view.PressButton(ui.Point{X: x(.5), Y: y}, 0, 1)
	view.ReleaseButton(ui.Point{X: x(.625), Y: y}, 0)
	view.PressButton(ui.Point{X: x(.625), Y: y}, 0, 1)
	view.ReleaseButton(ui.Point{X: x(.75), Y: y}, 0)
	span, ok := a.timelineSelection(&item)
	if !ok || span.Start != timeline.Second || span.End != timeline.Second+timeline.Second/2 {
		t.Fatalf("selection for export = %+v", span)
	}
	one, err := exportSelectionAsset(context.Background(), item, span, dir, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	two, err := exportSelectionAsset(context.Background(), item, span, dir, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(one) != "选区素材_原始选区.wav" || filepath.Base(two) != "选区素材_原始选区 (2).wav" {
		t.Fatalf("selection export names = %s, %s", one, two)
	}
	rendered, _, err := media.Waveform(context.Background(), one, func(float64) {})
	if err != nil || rendered.Duration < span.End-span.Start-1000 || rendered.Duration > span.End-span.Start+1000 {
		t.Fatalf("selection duration = %d, error %v", rendered.Duration, err)
	}
	decoder, err := media.OpenAudio(one)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	samples := make([]float32, 4096)
	n, err := decoder.Read(samples)
	if err != nil || n == 0 {
		t.Fatalf("read exported selection: %d samples, %v", n, err)
	}
	peak := float32(0)
	for _, sample := range samples[:n] {
		peak = max(peak, float32(math.Abs(float64(sample))))
	}
	if peak < .45 || peak > .7 {
		t.Fatalf("exported selection level = %.3f, want the second source interval", peak)
	}
	file, err := os.OpenFile(source, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte{0}); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := exportSelectionAsset(context.Background(), item, span, dir, func(float64) {}); err == nil ||
		!strings.Contains(err.Error(), "素材已改变") {
		t.Fatalf("changed source export error = %v", err)
	}
}

func TestExportAllLabelCountsOnlyExportableAssets(t *testing.T) {
	keep := []timeline.Clip{{Span: timeline.Span{End: timeline.Second}, Keep: true}}
	state := &app{}
	if label := state.exportAllLabel(); label != "导出全部" {
		t.Fatalf("empty export-all label = %q", label)
	}
	state.assets = []*asset{
		{history: timeline.History{Clips: keep}},
		{history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: timeline.Second}}}}},
		{issue: "失败", history: timeline.History{Clips: keep}},
	}
	if label := state.exportAllLabel(); label != "导出全部（1 个素材）" {
		t.Fatalf("single export-all label = %q", label)
	}
	state.assets = append(state.assets, &asset{history: timeline.History{Clips: keep}})
	if label := state.exportAllLabel(); label != "导出全部（2 个素材）" {
		t.Fatalf("multiple export-all label = %q", label)
	}
}

func TestExportControlsSeparateCurrentAndAll(t *testing.T) {
	current := &asset{name: "当前.wav", info: media.Info{Duration: 2 * timeline.Second}}
	other := &asset{
		name: "其他.wav", info: media.Info{Duration: 2 * timeline.Second},
		history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: 2 * timeline.Second}, Keep: true}}},
	}
	state := &app{assets: []*asset{current, other}, selected: current, opts: defaultFilterOptions()}
	view := ui.NewTester(state.view, 930, 690)
	exportCurrent, _ := view.AccessByRole(ui.RoleButton, "导出当前素材")
	exportMore, _ := view.AccessByRole(ui.RoleMenuButton, "更多导出操作")
	if !exportCurrent.Disabled || exportMore.Disabled || state.canExportCurrent() || !state.canExport() {
		t.Fatalf("current/all availability is wrong: current=%t all=%t", state.canExportCurrent(), state.canExport())
	}
	if err := view.Click("更多导出操作"); err != nil {
		t.Fatal(err)
	}
	if menu := view.Menu(); !slices.Equal(menu, []string{"导出全部（1 个素材）…"}) {
		t.Fatalf("export-all menu = %q", menu)
	}
	view.CloseMenu()
	current.history.Clips = []timeline.Clip{{Span: timeline.Span{End: 2 * timeline.Second}, Keep: true}}
	state.touch()
	view.Frame()
	exportCurrent, _ = view.AccessByRole(ui.RoleButton, "导出当前素材")
	if exportCurrent.Disabled || !state.canExportCurrent() {
		t.Fatal("current export stayed disabled after the selected asset became exportable")
	}
}

func TestExportSplitButtonClicksCurrent(t *testing.T) {
	clicks := 0
	view := ui.NewTester(func() {
		exportAction(true, true, func() { clicks++ }, func(m *ui.Menu) { m.Item("导出全部") })
	}, 240, 80)
	if err := view.Click("导出当前素材"); err != nil {
		t.Fatal(err)
	}
	if clicks != 1 {
		t.Fatalf("export current clicks = %d, want 1", clicks)
	}
}

func TestActionPressUsesSpring(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		t.Run(fmt.Sprintf("reduce=%t", reduced), func(t *testing.T) {
			view := ui.NewTesterWith(func() {
				ui.Box().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					primaryAction("选择音视频…", true, func() {})
				})
			}, 240, 100, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced}})
			rest, ok := view.Find("选择音视频…")
			if !ok {
				t.Fatal("action is missing")
			}
			center := rest.Center()
			view.PressButton(center, 0, 1)
			view.Advance(40 * time.Millisecond)
			pressed, _ := view.Find("选择音视频…")
			if pressed.W >= rest.W || pressed.H >= rest.H {
				t.Fatalf("pressed action did not compress: rest=%+v pressed=%+v", rest, pressed)
			}
			view.ReleaseButton(center, 0)
			view.Advance(500 * time.Millisecond)
			settled, _ := view.Find("选择音视频…")
			if math.Abs(float64(settled.W-rest.W)) > .1 || math.Abs(float64(settled.H-rest.H)) > .1 {
				t.Fatalf("released action did not return: rest=%+v settled=%+v", rest, settled)
			}
		})
	}
}

func TestAssetRowsAnimateWithKeyedList(t *testing.T) {
	first := &asset{path: "first.wav", name: "第一段.wav"}
	second := &asset{path: "second.wav", name: "第二段.wav"}
	a := &app{assets: []*asset{first}, selected: first, opts: filterOptions{preset: "中等"}}
	view := ui.NewTester(a.view, 1180, 790)
	firstRow, ok := view.Find(first.name)
	if !ok {
		t.Fatal("first asset row is missing")
	}

	a.assets = append(a.assets, second)
	a.assetsChanged()
	a.touch()
	view.Frame()
	if !view.Animating() {
		t.Fatal("an inserted asset row does not animate")
	}
	if _, ok := view.Find(second.name); !ok {
		t.Fatal("an inserted asset row is missing")
	}
	view.Advance(500 * time.Millisecond)
	secondRow, ok := view.Find(second.name)
	if !ok || secondRow.Y != firstRow.Y+firstRow.H+2 {
		t.Fatalf("settled asset rows are misaligned: first=%+v second=%+v", firstRow, secondRow)
	}

	a.selectAsset(second)
	view.Frame()
	a.assets = []*asset{second}
	a.assetsChanged()
	a.touch()
	view.Frame()
	view.Advance(500 * time.Millisecond)
	if _, ok := view.Find(first.name); ok {
		t.Fatal("a removed asset row did not leave")
	}
}

func TestFilterSettingsBranchesDoNotOverlap(t *testing.T) {
	item := &asset{
		name: "口播.wav", path: "voice.wav",
		info: media.Info{Duration: 5 * timeline.Second, Rate: 48000, Channels: 1},
	}
	a := &app{assets: []*asset{item}, selected: item, opts: defaultFilterOptions()}
	view := ui.NewTester(a.view, 1180, 790)
	if err := view.Click("过滤设置"); err != nil {
		t.Fatal(err)
	}
	view.Advance(revealDuration + time.Millisecond)
	if err := view.Click("自定义"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if view.HasText("最短停顿") {
		t.Fatal("the preset summary stayed visible over the custom fields")
	}
	if !view.HasText("静音阈值 (dB)") {
		t.Fatal("the custom fields did not appear")
	}
}

func TestUISignalsStayTracked(t *testing.T) {
	item := &asset{
		name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second, Rate: 48000, Channels: 1},
		peaks: []timeline.Peak{{Min: -1000, Max: 1000}}, waveform: timeline.BuildWaveform([]timeline.Peak{{Min: -1000, Max: 1000}}),
		history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: 5 * timeline.Second}, Keep: true}}},
	}
	a := &app{assets: []*asset{item}, selected: item, opts: defaultFilterOptions()}
	view := ui.NewTester(a.view, 1180, 790)
	if err := view.Click("过滤设置"); err != nil {
		t.Fatal(err)
	}
	view.Advance(revealDuration + time.Millisecond)
	if err := view.Click("自定义"); err != nil {
		t.Fatal(err)
	}
	view.Advance(revealDuration + time.Millisecond)
	if got := view.Untracked(); len(got) != 0 {
		t.Fatalf("untracked reads: %v", got)
	}
	if got := view.OwnedWrites(); len(got) != 0 {
		t.Fatalf("owned writes: %v", got)
	}
	if got := view.StaticEffects(); len(got) != 0 {
		t.Fatalf("static effects: %v", got)
	}
	if got := view.StoreWrites(); len(got) != 0 {
		t.Fatalf("store writes: %v", got)
	}
}

func selectionExportFixture(t *testing.T) string {
	t.Helper()
	const rate = 48000
	const length = rate * 2
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	order := binary.LittleEndian
	_ = binary.Write(&wav, order, uint32(36+length*2))
	wav.WriteString("WAVEfmt ")
	_ = binary.Write(&wav, order, uint32(16))
	_ = binary.Write(&wav, order, uint16(1))
	_ = binary.Write(&wav, order, uint16(1))
	_ = binary.Write(&wav, order, uint32(rate))
	_ = binary.Write(&wav, order, uint32(rate*2))
	_ = binary.Write(&wav, order, uint16(2))
	_ = binary.Write(&wav, order, uint16(16))
	wav.WriteString("data")
	_ = binary.Write(&wav, order, uint32(length*2))
	for i := range length {
		amplitude := .2
		if i >= rate {
			amplitude = .6
		}
		sample := int16(amplitude * 32767 * math.Sin(float64(i)*2*math.Pi*440/rate))
		_ = binary.Write(&wav, order, sample)
	}
	path := filepath.Join(t.TempDir(), "选区素材.wav")
	if err := os.WriteFile(path, wav.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWaveformColumnCacheInvalidatesOnViewWaveformAndWidth(t *testing.T) {
	peaks := make([]timeline.Peak, 65536)
	for i := range peaks {
		value := int16(i%2000 + 100)
		peaks[i] = timeline.Peak{Min: -value, Max: value}
	}
	item := &asset{
		info:         media.Info{Duration: 10 * 60 * timeline.Second, Rate: 48000},
		waveform:     timeline.BuildWaveform(peaks),
		waveRevision: 1,
	}
	cache := waveformCache{}
	span := timeline.Span{End: 30 * timeline.Second}
	columns := item.waveformColumns(&cache, span, 1200)
	if len(columns) != 1200 || columns[0].Max == 12345 {
		t.Fatalf("unexpected cached columns: %d, %+v", len(columns), columns[0])
	}
	columns[0] = timeline.Peak{Max: 12345}
	if hit := item.waveformColumns(&cache, span, 1200); hit[0].Max != 12345 {
		t.Fatal("unchanged waveform inputs did not reuse cached columns")
	}
	span.Start = timeline.Second
	if changed := item.waveformColumns(&cache, span, 1200); changed[0].Max == 12345 {
		t.Fatal("view span change did not invalidate the waveform cache")
	}
	span.Start = 0
	if changed := item.waveformColumns(&cache, span, 900); len(changed) != 900 {
		t.Fatal("width change did not invalidate the waveform cache")
	}
	item.waveRevision++
	if changed := item.waveformColumns(&cache, span, 1200); len(changed) != 1200 {
		t.Fatal("waveform replacement did not invalidate the cache")
	}
}

func BenchmarkWaveformColumnsCache(b *testing.B) {
	rate, duration := 48000, int64(10*60)*timeline.Second
	peaks := make([]timeline.Peak, (rate*int(duration/timeline.Second))/timeline.PeakSamples)
	for i := range peaks {
		value := int16((i*37)%30000 + 1)
		peaks[i] = timeline.Peak{Min: -value, Max: value}
	}
	item := &asset{
		info:         media.Info{Duration: duration, Rate: rate},
		waveform:     timeline.BuildWaveform(peaks),
		waveRevision: 1,
	}
	span := timeline.Span{End: 30 * timeline.Second}
	cache := waveformCache{}
	b.Run("hit", func(b *testing.B) {
		item.waveformColumns(&cache, span, 1200)
		b.ReportAllocs()
		for b.Loop() {
			item.waveformColumns(&cache, span, 1200)
		}
	})
	b.Run("miss", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			item.waveRevision++
			item.waveformColumns(&cache, span, 1200)
		}
	})
}

func TestPlaybackOnlyUpdatesTimeline(t *testing.T) {
	p := &testPreviewPlayer{playing: true, at: time.Second}
	item := &asset{name: "音频", info: media.Info{Duration: 60 * timeline.Second}}
	a := &app{assets: []*asset{item}, selected: item, opts: defaultFilterOptions(), previewState: previewState{player: p, wasPlaying: true}}
	view := ui.NewTester(a.view, 930, 690)
	before := a.ui.rev.Get()
	a.refreshPreview()
	view.Frame()
	if a.ui.rev.Get() != before || !view.HasText("00:01.000") {
		t.Fatal("playback should update only the timeline")
	}
	p.Pause()
	a.refreshPreview()
	if a.ui.rev.Get() == before {
		t.Fatal("stop must refresh controls")
	}
}

func TestSelectionGripsAtViewportEdges(t *testing.T) {
	r := ui.Rect{W: 100}
	span := timeline.Span{End: 100}
	for _, sel := range []timeline.Span{{End: 4}, {Start: 96, End: 100}, {Start: 49, End: 50}} {
		left, right := selectionGripX(r, span, sel, true), selectionGripX(r, span, sel, false)
		if right-left < selectionGrip || left < selectionGrip/2 || right > r.W-selectionGrip/2 {
			t.Fatalf("grips %v: %v %v", sel, left, right)
		}
	}
}

func BenchmarkPlaybackUI(b *testing.B) {
	for _, count := range []int{1, 100, 500} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			p := &testPreviewPlayer{playing: true}
			a := &app{opts: defaultFilterOptions(), previewState: previewState{player: p, wasPlaying: true}}
			for i := range count {
				name := fmt.Sprint(i)
				a.assets = append(a.assets, &asset{name: name, path: name, info: media.Info{Duration: 317 * timeline.Second, Rate: 48000, Channels: 1}})
			}
			a.selected = a.assets[0]
			view := ui.NewTester(a.view, 1180, 790)
			view.Frame()
			b.ReportAllocs()
			for b.Loop() {
				p.at = (p.at + previewTickInterval) % (29 * time.Second)
				a.refreshPreview()
				view.Frame()
			}
		})
	}
}
