package main

import (
	"math"
	"sort"
	"time"

	"github.com/egoist/mygo/ui"

	s "github.com/egoist/mygo/style"
	"silencecut/internal/timeline"
)

const (
	detailDefault    = 30 * timeline.Second
	detailMinimum    = 2 * timeline.Second
	rulerHeight      = 22
	handleHeight     = 13
	hitRadius        = 6
	waveDragSlop     = 3
	selectionGrip    = 4
	boundaryNudge    = 100_000
	seekInterval     = 33 * time.Millisecond
	scrubSeekTimeout = 250 * time.Millisecond
	waveEdgeZone     = 24
	wavePanTick      = 16 * time.Millisecond
	wavePanRate      = .3
)

var (
	waveKeptInk    = s.Hex("#8BC8B3")
	waveRemovedInk = s.Hex("#EB9B8F")
	waveOverview   = s.Hex("#829A94")
	overviewWindow = s.Hex("#303C39")
)

type waveDragKind uint8

const (
	waveIdle waveDragKind = iota
	waveLocate
	waveBoundary
	wavePlayhead
	waveScrub
	waveSelectStart
	waveSelectEnd
	waveSelectMove
)

type waveGesture struct {
	kind              waveDragKind
	leftKeep, moved   bool
	at, end, min, max int64
	offset, viewStart int64
	position          int64
	selection, draft  timeline.Span
	x, lastX, width   float32
	lastSeek, lastPan time.Time
}

type overviewGesture struct {
	active, moved     bool
	offset, viewStart int64
	x                 float32
}

type timelineState struct {
	position     int64
	selection    timeline.Span
	viewStart    int64
	viewLength   int64
	waveFocused  bool
	waveDrag     waveGesture
	overviewDrag overviewGesture
	waveColumns  []timeline.Peak
}

type waveformCache struct {
	valid       bool
	revision    uint64
	span        timeline.Span
	rate, width int
	columns     []timeline.Peak
}

func (item *asset) waveformColumns(cache *waveformCache, span timeline.Span, width int) []timeline.Peak {
	width = max(1, width)
	if cache.valid && cache.revision == item.waveRevision && cache.span == span &&
		cache.rate == item.info.Rate && cache.width == width {
		return cache.columns
	}
	cache.columns = item.waveform.Columns(span, item.info.Rate, width, cache.columns)
	cache.valid, cache.revision, cache.span, cache.rate, cache.width =
		true, item.waveRevision, span, item.info.Rate, width
	return cache.columns
}

func (a *app) detailLength(duration int64) int64 {
	if a.viewLength == 0 {
		return min(duration, detailDefault)
	}
	return min(duration, a.viewLength)
}

func (a *app) followPlayhead() {
	duration := a.selected.info.Duration
	length := a.detailLength(duration)
	if a.position < a.viewStart || a.position > a.viewStart+length {
		a.viewStart = min(a.position, duration-length)
	}
}

func (a *app) setZoom(length int64) {
	duration := a.selected.info.Duration
	old := a.detailLength(duration)
	length = max(min(duration, detailMinimum), min(duration, length))
	anchor := a.position
	if anchor < a.viewStart || anchor > a.viewStart+old {
		anchor = a.viewStart + old/2
	}
	fraction := float64(anchor-a.viewStart) / float64(old)
	a.viewLength = length
	a.viewStart = max(0, min(duration-length, anchor-int64(fraction*float64(length))))
	a.scheduleRecovery()
	a.paintTimeline()
}

func (a *app) panWave(dx float32, duration, length int64, width float32) bool {
	if dx == 0 || width <= 0 || length >= duration {
		return false
	}
	delta := int64(math.Round(float64(length) * float64(dx) / float64(width)))
	if delta == 0 {
		delta = 1
		if dx < 0 {
			delta = -1
		}
	}
	next := max(0, min(duration-length, a.viewStart+delta))
	if next == a.viewStart {
		return true
	}
	a.viewStart = next
	a.scheduleRecovery()
	a.paintTimeline()
	return true
}

func (a *app) panWaveDrag(drag *waveGesture, x, width float32, duration, length int64, now time.Time) bool {
	elapsed := now.Sub(drag.lastPan)
	if elapsed < 0 {
		elapsed = 0
	}
	elapsed = min(elapsed, 50*time.Millisecond)
	drag.lastPan = now
	start := a.viewStart
	direction, depth := 0, float32(0)
	switch {
	case x < waveEdgeZone:
		direction, depth = -1, waveEdgeZone-x
	case x > width-waveEdgeZone:
		direction, depth = 1, x-(width-waveEdgeZone)
	}
	if direction != 0 && length < duration {
		if elapsed > 0 {
			factor := 1 + min(1, max(0, depth)/waveEdgeZone)
			delta := max(1, int64(math.Round(float64(length)*wavePanRate*float64(factor)*elapsed.Seconds())))
			a.viewStart = max(0, min(duration-length, a.viewStart+int64(direction)*delta))
		}
		if direction < 0 && a.viewStart > 0 || direction > 0 && a.viewStart < duration-length {
			a.kickWavePan()
		}
	}
	if a.viewStart != start {
		a.paintTimeline()
		return true
	}
	return false
}

func clipAt(clips []timeline.Clip, at int64) int {
	return sort.Search(len(clips), func(i int) bool { return clips[i].End > at })
}

func (a *app) stopPlayback() {
	a.filteredResume = false
	if a.player != nil {
		a.player.Pause()
	}
	a.wasPlaying = false
}

func (a *app) timeline() {
	item := a.selected
	duration := item.info.Duration
	minLength := min(duration, detailMinimum)
	ui.Column().Key("timeline").Style(s.Grow(1), s.MinHeight(300), s.Gap(10)).Children(func() {
		ui.Row().Style(s.Height(32), s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
			tabs := tabStrip("试听模式", a.ui.mode, []string{"过滤后", "原始"}, true, bound(a, func() bool { return !a.busy() && duration > 0 }), func(index int) {
				a.setPreviewMode(index == 1)
			})
			if item.info.Video {
				tabs.Description("过滤后试听使用系统播放器近似跳过切点，精确结果以导出文件为准")
			}
			ui.Spacer()
			a.timelineReadout(item, duration)
		})
		tools := ui.Row().Key("timeline-tools").Style(s.Width(s.Fill), s.Height(40), s.Align(s.Center), s.Gap(sectionGap), s.NoShrink(true)).Label("时间轴工具")
		tools.Children(func() {
			playing := bound(a, func() bool { return a.player != nil && a.player.Playing() })
			toolGroup := func(children func()) {
				ui.Row().Style(s.Gap(controlGap), s.Align(s.Center), s.NoShrink(true)).Children(children)
			}
			toolGroup(func() {
				flatAction(func() string {
					if playing() {
						return "暂停"
					}
					return "播放"
				}, bound(a, a.previewPlayable), a.togglePlay).Style(s.Width(38)).Children(func() {
					ui.Icon(func() *ui.SVG {
						if playing() {
							return iconPause
						}
						return iconPlay
					}).Style(s.Width(19), s.Height(19), s.TextColor(func() s.Color {
						a.ui.rev.Get()
						return actionColor(a.previewPlayable(), true)
					})).ContentTransition(ui.ContentTransition{Animation: switchAnimation})
				})
				iconButton(iconStop, "停止", bound(a, a.previewControlsReady), false, a.stopPreviewAndRewind).Description("停止并回到开头")
			})
			editable := bound(a, func() bool { _, ok := a.editSpan(); return !a.busy() && ok })
			toolGroup(func() {
				iconButton(iconKeep, "保留", editable, false, func() { a.edit(true) })
				iconButton(iconDiscard, "移除", editable, false, func() { a.edit(false) })
				iconButton(iconInvert, "反转短段", bound(a, func() bool {
					_, ok := a.editSpan()
					return !a.busy() && ok && a.ui.position.Get() < duration
				}), false, a.invertAtPlayhead).Description("从游标起反转最多 0.2 秒，止于当前片段边界")
			})
			toolGroup(func() {
				iconButton(iconUndo, "撤销", bound(a, func() bool { return !a.busy() && duration > 0 && item.history.CanUndo() }), false, func() { a.history(false) })
				iconButton(iconRedo, "重做", bound(a, func() bool { return !a.busy() && duration > 0 && item.history.CanRedo() }), false, func() { a.history(true) })
			})
			toolGroup(func() {
				iconButton(iconSample, "采集游标处音量", bound(a, func() bool { return !a.busy() && duration > 0 && len(item.peaks) > 0 }), false, a.sampleThreshold).Description("以采集的音量作为自定义阈值")
			})
			ui.Spacer()
			ui.Row().Key("zoom-controls").Style(s.Gap(controlGap), s.Align(s.Center), s.NoShrink(true)).Children(func() {
				iconButton(iconZoomOut, "缩小波形", bound(a, func() bool { return a.detailLength(duration) < duration }), false, func() { a.setZoom(a.detailLength(duration) * 3 / 2) })
				ui.Slider(a.ui.zoom, 0, 1).Key("zoom").Style(s.Width(64)).Label("波形缩放").Disabled(bound(a, func() bool { return duration <= minLength })).OnChange(func() {
					value := a.ui.zoom.Peek()
					a.setZoom(int64(math.Round(float64(duration) * math.Pow(float64(minLength)/float64(duration), value))))
					a.ui.zoom.Set(a.currentZoom())
					a.touch()
				})
				iconButton(iconZoomIn, "放大波形", bound(a, func() bool { return a.detailLength(duration) > minLength }), false, func() { a.setZoom(a.detailLength(duration) * 2 / 3) })
			})
		})
		pending := item.pendingWave
		ui.Show(bound(a, func() bool {
			return !item.offline && !a.previewAudioOnly && (item.info.Video || pending != nil && pending.info.Video)
		}), func() {
			ui.Box().Key("video-preview").Style(s.Grow(1.15), s.MinHeight(120), s.Align(s.Center), s.Justify(s.Center), s.Radius(surfaceRadius), s.Background(screen), s.BorderColor(border), s.BorderWidth(1), s.Overflow(s.Clip)).Children(func() {
				ui.DynamicOn(a.ui.previewRev.Get, func(uint64) {
					if a.filteredVideo != nil && a.filteredVideo.bitmap != nil {
						ui.Image(a.filteredVideo.bitmap).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill))
					}
					if a.video != nil {
						ui.Video(a.video).Fit(ui.Contain).Key(a.previewSeq).Style(s.Width(s.Fill), s.Height(s.Fill), s.Opacity(func() float32 {
							if a.video != nil && a.video.Ready() {
								return 1
							}
							return 0
						}), ui.Animate(opacityMotion))
					}
				})
				ui.Show(bound(a, func() bool {
					return pending == nil && (a.video == nil || !a.video.Ready()) && (a.filteredVideo == nil || !a.filteredVideo.ready)
				}), func() {
					ui.Column().Key("video-feedback").Style(
						s.Position(s.Absolute), s.Left(0), s.Top(0), s.Right(0), s.Bottom(0),
						s.Background(screen.Alpha(.72)), s.Align(s.Center), s.Justify(s.Center),
						s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)),
						ui.Animate(presenceMotion),
					).Children(func() { a.previewFeedback(item) })
				})
			})
		})
		ui.Show(bound(a, func() bool { return duration == 0 }), func() {
			placeholder := ui.Column().Key("wave").Style(
				s.Grow(1), s.MinHeight(112), s.Radius(surfaceRadius), s.Background(waveBack), s.BorderColor(border), s.BorderWidth(1),
				s.Overflow(s.Clip), s.Align(s.Center), s.Justify(s.Center),
				s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)),
				ui.Animate(&ui.Transition{Animation: switchAnimation, Opacity: true, ExitDuration: closeDuration, ExitEase: ui.EaseIn}),
			).
				Label(bound(a, func() string {
					if item.pendingWave != nil {
						return "正在分析的音频波形"
					}
					return ""
				}))
			placeholder.Children(func() {
				ui.Show(bound(a, func() bool { return item.pendingWave != nil }), func() {
					pendingWave := item.pendingWave
					ui.Box().Key(item.path).Style(s.Width(s.Fill), s.Height(s.Fill), s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)),
						ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: revealDuration, Ease: ui.EaseOut}, Opacity: true})).Draw(func(p *ui.Painter, r ui.Rect) {
						span := timeline.Span{End: detailDefault}
						body := ui.Rect{X: r.X, Y: r.Y + rulerHeight, W: r.W, H: r.H - rulerHeight}
						mid := body.Y + body.H/2
						drawTimeRuler(p, r, span)
						p.Line(body.X, mid, body.X+body.W, mid, 1, border)
						a.waveColumns = pendingWave.wave.Columns(span, pendingWave.info.Rate, max(1, int(body.W)), a.waveColumns)
						drawEnvelope(p, body, a.waveColumns, pendingWave.wave.Amplitude, func(float32) s.Color { return waveOverview })
					})
				}, func() {
					ui.Column().Style(s.Padding(railInset)).Children(func() {
						switch {
						case item.analyzing:
							ui.Text("正在分析素材…").Style(s.FontSize(13), s.TextColor(muted))
						case item.issue != "":
							ui.Text(item.issue).Style(s.FontSize(12), s.TextColor(waveRemovedInk))
						default:
							ui.Text("素材待分析").Style(s.FontSize(13), s.TextColor(muted))
						}
					})
				})
			})
			ui.Box().Key("overview").Style(s.Height(28), s.NoShrink(true), s.Radius(controlRadius), s.Background(waveBack), s.BorderColor(border), s.BorderWidth(1))
		}, func() {
			a.wave(item, duration)
			a.overview(item, duration, func() bool { return !a.busy() && duration > 0 })
		})
	})
}

func (a *app) timelineReadout(item *asset, duration int64) {
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Text(func() string { return clock(a.ui.position.Get()) }).Style(s.FontFeatures("tnum"), s.FontSize(16), s.FontWeight(s.Bold))
		if duration == 0 {
			return
		}
		ui.Text("/ "+clock(duration)).Style(s.FontFeatures("tnum"), s.FontSize(12), s.TextColor(muted))
		ui.Text(bound(a, func() string {
			kept := item.keptDuration()
			if kept == 0 {
				return "无保留片段"
			}
			return "保留 " + clock(kept)
		})).Style(s.FontFeatures("tnum"), s.FontSize(12), s.TextColor(func() s.Color {
			if item.keptDuration() == 0 {
				return waveRemovedInk
			}
			return waveKeptInk
		}))
	})
}

func (a *app) invertAtPlayhead() {
	clips := a.selected.history.Clips
	i := clipAt(clips, a.position)
	if i < len(clips) {
		a.stopPlayback()
		a.selected.history.Edit(timeline.Span{Start: a.position, End: min(clips[i].End, a.position+200_000)}, !clips[i].Keep)
		a.markProject()
		a.selection = timeline.Span{}
		a.touch()
	}
}

func (a *app) wave(item *asset, duration int64) {
	var e ui.Element
	var canvas ui.Element
	e = ui.Box().Key("wave").Style(
		s.Grow(1), s.MinHeight(112), s.Radius(surfaceRadius), s.Background(waveBack), s.BorderColor(border), s.BorderWidth(1),
		s.Overflow(s.Clip), s.Cursor(a.ui.waveCursor),
		s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)),
		ui.Animate(&ui.Transition{Animation: switchAnimation, Opacity: true, ExitDuration: closeDuration, ExitEase: ui.EaseIn}),
	).
		Role(ui.RoleSlider).Focusable().FocusRing(true).ReadOnly(bound(a, func() bool { return a.busy() || duration <= 0 })).Orientation(ui.Horizontal).
		Range(0, float64(duration)/float64(timeline.Second), func() float64 { return float64(a.ui.position.Get()) / float64(timeline.Second) }).Step(.1).
		Label("音频波形和播放位置").
		Description("点击定位，拖动建立选区，拖动选区内部移动，拖动两端调整范围。Escape 取消拖动或清除选区。横向滚动平移视图，左右方向键移动游标，Alt 加左右方向键调整当前片段起点，Alt+Shift 调整终点").
		Value(bound(a, func() string {
			value := clock(a.ui.position.Get())
			if selected, ok := a.timelineSelection(item); ok {
				value += " · 选区 " + clock(selected.Start) + " 至 " + clock(selected.End)
			} else if i := clipAt(item.history.Clips, a.position); i < len(item.history.Clips) {
				kind := "移除片段"
				if item.history.Clips[i].Keep {
					kind = "保留片段"
				}
				value += " · " + kind
			}
			return value
		})).
		ContextMenu(a.waveMenu(item)).
		OnMenuPress(func(at ui.Point) {
			if a.selected != item || a.busy() {
				return
			}
			x, _, ok := e.WindowToLocal(at.X, at.Y)
			if !ok {
				return
			}
			a.seek(a.viewStart + waveTime(x, e.Bounds().W, a.detailLength(duration)))
			a.paintTimeline()
		}).
		OnPointer(func(ev ui.PointerEvent) {
			if a.selected != item {
				return
			}
			width := e.Bounds().W
			length := a.detailLength(duration)
			switch ev.Kind {
			case ui.PointerPress:
				if a.busy() || width <= 0 || a.waveDrag.kind != waveIdle || a.overviewDrag.active {
					return
				}
				if ev.Button == 0 {
					a.beginWave(item, ev.X, ev.Y, width, length, ui.Current().Now())
					a.setWaveCursor(item, ev.X, ev.Y, width, length, true)
				}
			case ui.PointerMove:
				if ev.Button == 0 && !a.busy() && width > 0 && a.waveDrag.kind != waveIdle && a.waveDrag.markMovement(ev.X, ui.Current().Now()) {
					now := ui.Current().Now()
					a.waveDrag.lastX, a.waveDrag.width = ev.X, width
					a.panWaveDrag(&a.waveDrag, ev.X, width, duration, length, now)
					a.updateWaveDrag(now, item, ev.X, width, length, true)
					a.setWaveCursor(item, ev.X, ev.Y, width, length, true)
				}
			case ui.PointerRelease, ui.PointerCancel:
				if a.waveDrag.kind == waveIdle {
					return
				}
				if ev.Kind == ui.PointerCancel || ev.Button != 0 || a.busy() || width <= 0 {
					a.cancelWave()
				} else {
					a.finishWave(item, ev.X, ev.Y, width, length, ui.Current().Now())
				}
			}
		}).OnPointerMove(func(x, y float32) {
		if a.selected == item {
			a.setWaveCursor(item, x, y, e.Bounds().W, a.detailLength(duration), true)
		}
	}).OnHover(func(over bool) {
		if !over && a.waveDrag.kind == waveIdle {
			a.ui.waveCursor.Set(s.CursorCrosshair)
		}
	}).OnScroll(func(ev ui.ScrollEvent) bool {
		if a.busy() || a.waveDrag.kind != waveIdle || a.overviewDrag.active {
			return false
		}
		dx := ev.DX
		if dx == 0 && ev.Mods&ui.Shift != 0 {
			dx = ev.DY
		}
		return a.panWave(dx, duration, a.detailLength(duration), e.Bounds().W)
	})
	e.OnFocus(func(focused bool) { a.waveFocused = focused })
	e.OnShortcut(0, ui.KeyLeft, func() { a.nudgeWave(-100_000) })
	e.OnShortcut(0, ui.KeyRight, func() { a.nudgeWave(100_000) })
	e.OnShortcut(ui.Alt, ui.KeyLeft, func() { a.nudgeCurrentBoundary(true, -boundaryNudge) })
	e.OnShortcut(ui.Alt, ui.KeyRight, func() { a.nudgeCurrentBoundary(true, boundaryNudge) })
	e.OnShortcut(ui.Alt|ui.Shift, ui.KeyLeft, func() { a.nudgeCurrentBoundary(false, -boundaryNudge) })
	e.OnShortcut(ui.Alt|ui.Shift, ui.KeyRight, func() { a.nudgeCurrentBoundary(false, boundaryNudge) })
	e.Children(func() {
		a.cachedWave(item, true, func(p *ui.Painter, r ui.Rect) {
			a.drawWaveBase(p, r, item, a.detailLength(duration))
		})
		canvas = waveOverlay().Key(item.path).Draw(func(p *ui.Painter, r ui.Rect) {
			a.drawWaveOverlay(p, r, item, a.detailLength(duration))
		})
		ui.Show(bound(a, func() bool { return (!item.info.Video || a.previewAudioOnly) && a.previewIssue != "" }), func() {
			ui.Box().Key("audio-preview-feedback").Style(
				s.Position(s.Absolute), s.Right(8), s.Bottom(8), s.Radius(controlRadius), s.Padding(6, 8),
				s.MaxWidth(func() float32 { return max(0, e.Bounds().W-16) }), s.Background(rail),
				s.Enter(s.Opacity(0), s.Y(2)), s.Exit(s.Opacity(0), s.Y(2)),
				ui.Animate(presenceTransition()),
			).Children(func() { a.previewFeedback(item) })
		})
	})
	ui.Effect(func() {
		a.ui.timelineRev.Get()
		a.ui.position.Get()
		a.ui.viewStart.Get()
		if canvas.Valid() {
			canvas.Repaint()
		}
	})
}

func waveOverlay() ui.Element {
	return ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Bottom(0))
}

// MyGo invalidates a cached layer when its child repaints.
func (a *app) cachedWave(item *asset, detail bool, draw func(*ui.Painter, ui.Rect)) {
	ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Cache().Children(func() {
		canvas := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(draw)
		var previous struct {
			wave, history uint64
			start, length int64
		}
		ui.Effect(func() {
			a.ui.timelineRev.Get()
			key := previous
			key.wave = item.waveRevision
			if detail {
				key.start, key.length = a.ui.viewStart.Get(), a.ui.viewLength.Get()
				key.history = item.history.Revision()
			}
			if key != previous {
				previous = key
				canvas.Repaint()
			}
		})
	})
}

func (a *app) nudgeWave(delta int64) {
	a.selection = timeline.Span{}
	a.stopPlayback()
	a.seek(a.position + delta)
	a.followPlayhead()
	a.paintTimeline()
}

func (a *app) waveMenu(item *asset) func(*ui.Menu) {
	return func(m *ui.Menu) {
		enabled := !a.busy() && a.selected == item && item.info.Duration > 0
		playable := enabled && a.previewPlayable()
		m.Item("从此处播放/暂停").Disabled(!playable).OnClick(a.togglePlay)
		if _, ok := a.timelineSelection(item); ok {
			m.Item("导出原始选区…").Disabled(!enabled || item.offline || item.issue != "").OnClick(a.chooseSelectionExport)
		}
		m.Separator()
		editable := false
		if enabled {
			_, editable = a.editSpan()
		}
		m.Item("保留").Disabled(!editable).OnClick(func() { a.edit(true) })
		m.Item("移除").Disabled(!editable).OnClick(func() { a.edit(false) })
		m.Separator()
		m.Item("撤销").Disabled(!enabled || !item.history.CanUndo()).OnClick(func() { a.history(false) })
		m.Item("重做").Disabled(!enabled || !item.history.CanRedo()).OnClick(func() { a.history(true) })
	}
}

func (a *app) beginWave(item *asset, x, y, width float32, length int64, now time.Time) {
	span := timeline.Span{Start: a.viewStart, End: a.viewStart + length}
	at := span.Start + waveTime(x, width, length)
	kind, boundary := waveHit(item.history.Clips, span, a.selection, a.position, width, x, y, at)
	a.stopPlayback()
	drag := waveGesture{kind: kind, x: x, lastX: x, width: width, at: at, end: at, position: a.position, selection: a.selection, viewStart: a.viewStart, lastPan: now}
	switch kind {
	case waveBoundary:
		left, right := item.history.Clips[boundary], item.history.Clips[boundary+1]
		drag.at, drag.end, drag.min, drag.max, drag.leftKeep = left.End, left.End, left.Start, right.End, left.Keep
	case wavePlayhead:
		drag.end, drag.offset = a.position, a.position-at
	case waveScrub:
		drag.end = a.position
	case waveSelectStart:
		drag.offset = a.selection.Start - at
	case waveSelectEnd:
		drag.offset = a.selection.End - at
	}
	a.waveDrag = drag
}

func (drag *waveGesture) markMovement(x float32, now time.Time) bool {
	if !drag.moved && math.Abs(float64(x-drag.x)) >= waveDragSlop {
		drag.moved = true
		drag.lastPan = now
	}
	return drag.moved
}

func (a *app) finishWave(item *asset, x, y, w float32, length int64, now time.Time) {
	drag := &a.waveDrag
	if drag.markMovement(x, now) {
		a.updateWaveDrag(now, item, x, w, length, false)
	} else {
		at := a.viewStart + waveTime(x, w, length)
		if y >= rulerHeight && drag.kind != waveSelectStart && drag.kind != waveSelectEnd &&
			(at < a.selection.Start || at >= a.selection.End) {
			a.selection = timeline.Span{}
		}
		if at != a.position {
			a.seek(at)
		}
	}
	a.scheduleRecovery()
	*drag = waveGesture{}
	a.touch()
}

func (a *app) updateWaveDrag(now time.Time, item *asset, x, w float32, length int64, pressed bool) {
	drag := &a.waveDrag
	drag.lastX, drag.width = x, w
	duration := item.info.Duration
	at := a.viewStart + waveTime(x, w, length)
	target := at + drag.offset
	if x < 0 || x > w {
		target = at
	}
	switch drag.kind {
	case wavePlayhead, waveScrub:
		a.position = max(0, min(duration, target))
		a.seekDraggedPosition(now, !pressed)
	case waveBoundary:
		delta := int64(math.Round(float64(x-drag.x) / float64(w) * float64(length)))
		drag.end = max(drag.min, min(drag.max, drag.at+delta))
		if !pressed && drag.end != drag.at {
			item.history.Edit(timeline.Span{Start: min(drag.at, drag.end), End: max(drag.at, drag.end)}, (drag.end > drag.at) == drag.leftKeep)
			a.markProject()
			a.seek(drag.end)
		}
	case waveLocate:
		drag.draft = timeline.Span{Start: min(drag.at, at), End: max(drag.at, at)}
	case waveSelectStart:
		drag.draft = timeline.Span{Start: max(0, min(target, drag.selection.End-1)), End: drag.selection.End}
	case waveSelectEnd:
		drag.draft = timeline.Span{Start: drag.selection.Start, End: min(duration, max(target, drag.selection.Start+1))}
	case waveSelectMove:
		size := drag.selection.End - drag.selection.Start
		pointer := a.viewStart + int64(math.Round(float64(x)/float64(w)*float64(length)))
		start := max(0, min(duration-size, drag.selection.Start+pointer-drag.at))
		drag.draft = timeline.Span{Start: start, End: start + size}
	}
	if !pressed && drag.draft.End > drag.draft.Start {
		a.selection = drag.draft
	}
	a.paintTimeline()
}

func (a *app) seekDraggedPosition(now time.Time, final bool) {
	drag := &a.waveDrag
	if a.position == drag.end {
		return
	}
	if !final && !drag.lastSeek.IsZero() {
		elapsed := now.Sub(drag.lastSeek)
		if elapsed < seekInterval {
			return
		}
		if a.previewUsesVideoClock() && a.player != nil && elapsed < scrubSeekTimeout {
			delta := a.player.Position().Microseconds() - drag.end
			if delta < -1_000 || delta > 1_000 {
				return
			}
		}
	}
	a.seek(a.position)
	drag.lastSeek, drag.end = now, a.position
}

func (a *app) cancelWave() {
	drag := &a.waveDrag
	a.viewStart = drag.viewStart
	if a.position != drag.position || (drag.kind == wavePlayhead || drag.kind == waveScrub) && drag.end != drag.position {
		a.seek(drag.position)
	}
	a.scheduleRecovery()
	*drag = waveGesture{}
	a.ui.waveCursor.Set(s.CursorCrosshair)
	a.touch()
}

func (a *app) setWaveCursor(item *asset, x, y, w float32, length int64, over bool) {
	if !over || item == nil || w <= 0 || a.overviewDrag.active {
		a.ui.waveCursor.Set(s.CursorCrosshair)
		return
	}
	drag := a.waveDrag
	kind := drag.kind
	if kind == waveIdle {
		span := timeline.Span{Start: a.viewStart, End: a.viewStart + length}
		kind, _ = waveHit(item.history.Clips, span, a.selection, a.position, w, x, y, span.Start+waveTime(x, w, length))
	}
	switch kind {
	case wavePlayhead, waveSelectMove, waveScrub:
		if drag.moved || kind == waveScrub {
			a.ui.waveCursor.Set(s.CursorGrabbing)
		} else {
			a.ui.waveCursor.Set(s.CursorGrab)
		}
	case waveBoundary, waveSelectStart, waveSelectEnd:
		a.ui.waveCursor.Set(s.CursorResizeEW)
	default:
		a.ui.waveCursor.Set(s.CursorCrosshair)
	}
}

func waveHit(clips []timeline.Clip, span, selection timeline.Span, position int64, w, x, y float32, at int64) (waveDragKind, int) {
	r := ui.Rect{W: w}
	playhead := position >= span.Start && position <= span.End && math.Abs(float64(x-playheadX(r, span, position))) <= hitRadius
	if y < rulerHeight {
		if playhead {
			return wavePlayhead, -1
		}
		return waveScrub, -1
	}
	if y < rulerHeight+handleHeight {
		tolerance := int64(math.Ceil(float64(span.End-span.Start) * hitRadius / float64(w)))
		if boundary := nearestBoundary(clips, at, tolerance); boundary >= 0 &&
			clips[boundary].End > span.Start && clips[boundary].End < span.End &&
			math.Abs(float64(x-timeX(r, span, clips[boundary].End))) <= hitRadius {
			return waveBoundary, boundary
		}
	}
	if selection.End > selection.Start && selection.End > span.Start && selection.Start < span.End {
		best := float64(hitRadius)
		kind := waveIdle
		for i, edge := range [...]int64{selection.Start, selection.End} {
			if edge >= span.Start && edge <= span.End {
				distance := math.Abs(float64(x - selectionGripX(r, span, selection, i == 0)))
				if distance <= best {
					best, kind = distance, waveSelectStart+waveDragKind(i)
				}
			}
		}
		if kind != waveIdle {
			return kind, -1
		}
		if at >= selection.Start && at < selection.End {
			return waveSelectMove, -1
		}
	}
	if playhead {
		return wavePlayhead, -1
	}
	return waveLocate, -1
}

func waveTime(x, width float32, length int64) int64 {
	if width <= 0 {
		return 0
	}
	return int64(math.Round(float64(max(0, min(x, width))) / float64(width) * float64(length)))
}

func nearestBoundary(clips []timeline.Clip, at, tolerance int64) int {
	i := clipAt(clips, at)
	if i > 0 && (i >= len(clips)-1 || at-clips[i-1].End <= clips[i].End-at) {
		i--
	}
	if i+1 >= len(clips) || clips[i].End < at-tolerance || clips[i].End > at+tolerance {
		return -1
	}
	return i
}

func timeX(r ui.Rect, span timeline.Span, at int64) float32 {
	return r.X + r.W*float32(float64(at-span.Start)/float64(span.End-span.Start))
}

func selectionGripX(r ui.Rect, span, selection timeline.Span, start bool) float32 {
	left, right := timeX(r, span, selection.Start), timeX(r, span, selection.End)
	inset := float32(selectionGrip) / 2
	if selection.Start >= span.Start && selection.End <= span.End && min(right, r.X+r.W-inset)-max(left, r.X+inset) < selectionGrip {
		left = max(r.X+inset, min(r.X+r.W-inset-selectionGrip, (left+right-selectionGrip)/2))
		right = left + selectionGrip
	}
	x := right
	if start {
		x = left
	}
	return max(r.X+inset, min(r.X+r.W-inset, x))
}

func (a *app) nudgeCurrentBoundary(start bool, delta int64) {
	if a.selected == nil || a.selected.info.Duration <= 0 || a.busy() {
		return
	}
	clips := a.selected.history.Clips
	index := clipAt(clips, min(a.position, a.selected.info.Duration-1))
	boundary := index
	if !start {
		boundary++
	}
	if boundary <= 0 || boundary >= len(clips) {
		return
	}
	left, right := clips[boundary-1], clips[boundary]
	at := left.End
	target := max(left.Start, min(right.End, at+delta))
	if target == at {
		return
	}
	a.stopPlayback()
	a.selected.history.Edit(timeline.Span{Start: min(at, target), End: max(at, target)}, (target > at) == left.Keep)
	a.markProject()
	a.seek(target)
	a.touch()
}
