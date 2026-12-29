package main

import (
	"math"
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"
	"silencecut/internal/timeline"
)

type uiSignals struct {
	ctx             *ui.Context
	rev             *ui.Signal[uint64]
	settingsOpen    *ui.Signal[bool]
	confirmRefilter *ui.Signal[bool]
	preset          *ui.Signal[int]
	ends            *ui.Signal[bool]
	level           *ui.Signal[string]
	before          *ui.Signal[string]
	after           *ui.Signal[string]
	zoom            *ui.Signal[float64]
	mode            *ui.Signal[int]
	timelineRev     *ui.Signal[uint64]
	position        *ui.Signal[int64]
	selection       *ui.Signal[timeline.Span]
	viewStart       *ui.Signal[int64]
	viewLength      *ui.Signal[int64]
	assets          *ui.Signal[[]*asset]
	selectedRev     *ui.Signal[uint64]
	previewRev      *ui.Signal[uint64]
	dragActive      *ui.Signal[bool]
	waveCursor      *ui.Signal[s.CursorShape]
	overviewCursor  *ui.Signal[s.CursorShape]
	previewTimer    func()
	recoveryTimer   func()
	noticeTimer     func()
	wavePanTimer    func()
}

func (a *app) ensureUI() {
	if a.ui.rev == nil {
		a.ui.rev = ui.NewSignal(uint64(0))
		a.ui.settingsOpen = ui.NewSignal(false)
		a.ui.confirmRefilter = ui.NewSignal(false)
		a.ui.preset = ui.NewSignal(max(0, indexPreset(a.opts.preset)))
		a.ui.ends = ui.NewSignal(a.opts.ends)
		a.ui.level = ui.NewSignal(a.opts.level)
		a.ui.before = ui.NewSignal(a.opts.before)
		a.ui.after = ui.NewSignal(a.opts.after)
		a.ui.zoom = ui.NewSignal(float64(0))
		a.ui.mode = ui.NewSignal(0)
		a.ui.timelineRev = ui.NewSignal(uint64(0))
		a.ui.position = ui.NewSignal(a.position)
		a.ui.selection = ui.NewSignal(a.selection)
		a.ui.viewStart = ui.NewSignal(a.viewStart)
		a.ui.viewLength = ui.NewSignal(a.viewLength)
		a.ui.assets = ui.NewSignalFunc(slices.Clone(a.assets), slices.Equal)
		a.ui.selectedRev = ui.NewSignal(uint64(0))
		a.ui.previewRev = ui.NewSignal(uint64(0))
		a.ui.dragActive = ui.NewSignal(false)
		a.ui.waveCursor = ui.NewSignal(s.CursorCrosshair)
		a.ui.overviewCursor = ui.NewSignal(s.CursorCrosshair)
	}
	if a.commands.Open == nil {
		state := command.NewState()
		state.Label = "命令面板"
		state.Placeholder = "搜索命令"
		state.EmptyText = "没有匹配的命令"
		state.Height = 6 * max(float32(48), appTheme.FontSize*1.5+28)
		a.commands = *state
	}
}

func (a *app) timer(delay time.Duration, fn func()) func() {
	if a.ui.ctx == nil {
		return func() {}
	}
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	return a.ui.ctx.After(delay, fn)
}

func (a *app) touch() {
	a.ensureUI()
	a.paintTimeline()
	a.ui.rev.Update(func(v uint64) uint64 { return v + 1 })
	a.kickTimers()
	a.syncPreviewThumbBar()
}

func (a *app) syncUISignals() {
	a.ui.preset.Set(max(0, indexPreset(a.opts.preset)))
	a.ui.ends.Set(a.opts.ends)
	a.ui.level.Set(a.opts.level)
	a.ui.before.Set(a.opts.before)
	a.ui.after.Set(a.opts.after)
	a.ui.zoom.Set(a.currentZoom())
}

func (a *app) paintTimeline() {
	if a.ui.position == nil {
		return
	}
	a.ui.position.Set(a.position)
	a.ui.selection.Set(a.selection)
	a.ui.viewStart.Set(a.viewStart)
	a.ui.viewLength.Set(a.viewLength)
	a.ui.timelineRev.Update(func(v uint64) uint64 { return v + 1 })
	if a.ui.mode != nil {
		mode := 0
		if a.originalPreview {
			mode = 1
		}
		a.ui.mode.Set(mode)
	}
}

func (a *app) assetsChanged() {
	a.ensureUI()
	a.ui.assets.Set(slices.Clone(a.assets))
}

func (a *app) selectionChanged() {
	a.ensureUI()
	a.paintTimeline()
	a.ui.zoom.Set(a.currentZoom())
	a.ui.waveCursor.Set(s.CursorCrosshair)
	a.ui.overviewCursor.Set(s.CursorCrosshair)
	a.ui.selectedRev.Update(func(v uint64) uint64 { return v + 1 })
}

func (a *app) previewChanged() {
	a.ensureUI()
	a.ui.previewRev.Update(func(v uint64) uint64 { return v + 1 })
}

func (a *app) currentZoom() float64 {
	if a.selected == nil || a.selected.info.Duration <= 0 {
		return 0
	}
	duration := a.selected.info.Duration
	minLength := min(duration, detailMinimum)
	if duration <= minLength {
		return 0
	}
	length := a.detailLength(duration)
	return math.Log(float64(duration)/float64(length)) / math.Log(float64(duration)/float64(minLength))
}

func indexPreset(name string) int {
	for i, preset := range presets {
		if preset == name {
			return i
		}
	}
	return 0
}

func bound[T any](a *app, fn func() T) func() T {
	return func() T {
		a.ensureUI()
		a.ui.rev.Get()
		return fn()
	}
}

func readBool[T ui.BoolValue](v T) func() bool {
	switch x := any(v).(type) {
	case bool:
		return func() bool { return x }
	case func() bool:
		return x
	case *ui.Signal[bool]:
		return x.Get
	case *ui.Memo[bool]:
		return x.Get
	case *ui.Async[bool]:
		return x.Get
	}
	return func() bool { return false }
}

func notBool[T ui.BoolValue](v T) func() bool {
	read := readBool(v)
	return func() bool { return !read() }
}

func (a *app) clearRefilter() {
	a.ensureUI()
	a.refilter = nil
	a.refilterCount = 0
	a.ui.confirmRefilter.Set(false)
	a.touch()
}

func (a *app) kickTimers() {
	a.kickPreviewLoop()
	a.kickRecoveryLoop()
	a.kickNoticeTimer()
	a.kickWavePan()
}

func (a *app) kickPreviewLoop() {
	if a.ui.ctx == nil || a.closing || a.ui.previewTimer != nil {
		return
	}
	delay, ok := a.previewNextDelay()
	if !ok {
		return
	}
	a.ui.previewTimer = a.timer(delay, func() {
		a.ui.previewTimer = nil
		a.refreshPreview()
	})
}

func (a *app) refreshPreview() {
	steady := a.wasPlaying && a.previewSince.IsZero() && (a.filteredVideo == nil || a.filteredVideo.ready) && !a.waveDrag.moved
	a.previewTickOnce()
	if !steady || !a.wasPlaying || a.player == nil || !a.player.Playing() {
		a.touch()
		return
	}
	a.ui.position.Set(a.position)
	a.ui.viewStart.Set(a.viewStart)
	a.kickPreviewLoop()
}

func (a *app) kickRecoveryLoop() {
	if a.ui.ctx == nil || a.closing || a.ui.recoveryTimer != nil || a.recoveryAt.IsZero() {
		return
	}
	delay := time.Until(a.recoveryAt)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	a.ui.recoveryTimer = a.timer(delay, func() {
		a.ui.recoveryTimer = nil
		a.recoveryTickOnce()
		a.touch()
	})
}

func (a *app) kickNoticeTimer() {
	if a.ui.ctx == nil || a.closing || a.ui.noticeTimer != nil || a.noticeUntil.IsZero() {
		return
	}
	delay := time.Until(a.noticeUntil)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	a.ui.noticeTimer = a.timer(delay, func() {
		a.ui.noticeTimer = nil
		a.expireNoticeOnce()
		a.touch()
	})
}

func (a *app) kickWavePan() {
	if a.ui.ctx == nil || a.closing || a.ui.wavePanTimer != nil {
		return
	}
	drag := &a.waveDrag
	if drag.kind == waveIdle || !drag.moved || drag.width <= 0 || a.selected == nil ||
		drag.lastX >= waveEdgeZone && drag.lastX <= drag.width-waveEdgeZone {
		return
	}
	a.ui.wavePanTimer = a.timer(wavePanTick, func() {
		a.ui.wavePanTimer = nil
		if a.closing || a.selected == nil || a.waveDrag.kind == waveIdle {
			return
		}
		drag := &a.waveDrag
		duration := a.selected.info.Duration
		length := a.detailLength(duration)
		a.panWaveDrag(drag, drag.lastX, drag.width, duration, length, a.ui.ctx.Now())
		a.updateWaveDrag(a.ui.ctx.Now(), a.selected, drag.lastX, drag.width, length, true)
		a.touch()
	})
}
