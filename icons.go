package main

import (
	_ "embed"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed assets/silencecut.svg
var appIconSVG []byte

var appIcon = ui.MustParseSVG(appIconSVG)

func editorIcon(shape string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">` + shape + `</svg>`))
}

var (
	iconPlay    = editorIcon(`<path d="M8 4.8v14.4L19 12Z" fill="currentColor"/>`)
	iconPause   = editorIcon(`<rect x="7" y="5" width="3" height="14" rx=".75" fill="currentColor"/><rect x="14" y="5" width="3" height="14" rx=".75" fill="currentColor"/>`)
	iconStop    = editorIcon(`<rect x="6" y="6" width="12" height="12" rx="1.5" fill="currentColor"/>`)
	iconZoomOut = editorIcon(`<circle cx="10" cy="10" r="6"/><path d="m14.5 14.5 5 5M7.25 10h5.5"/>`)
	iconZoomIn  = editorIcon(`<circle cx="10" cy="10" r="6"/><path d="m14.5 14.5 5 5M7.25 10h5.5M10 7.25v5.5"/>`)
	iconKeep    = editorIcon(`<circle cx="12" cy="12" r="8"/><path d="m8.4 12 2.4 2.4 4.8-4.8"/>`)
	iconDiscard = editorIcon(`<circle cx="12" cy="12" r="8"/><path d="m6.3 6.3 11.4 11.4"/>`)
	iconInvert  = editorIcon(`<path d="M4 8h14m-3-3 3 3-3 3M20 16H6m3-3-3 3 3 3"/>`)
	iconUndo    = editorIcon(`<path d="M9 5 4 10l5 5M4 10h10a5 5 0 0 1 0 10h-2"/>`)
	iconRedo    = editorIcon(`<path d="m15 5 5 5-5 5m5-5H10a5 5 0 0 0 0 10h2"/>`)
	iconSample  = editorIcon(`<path d="M4 18a8 8 0 0 1 16 0M7 18h12M12 18l4-8"/><circle cx="12" cy="18" r="1.4" fill="currentColor" stroke="none"/>`)
	iconAudio   = editorIcon(`<path d="M3 12h2m3-4v8m4-12v16m4-13v10m4-6v2"/>`)
	iconVideo   = editorIcon(`<rect x="3" y="5" width="18" height="14" rx="2"/><path d="M8 5v14m8-14v14M3 10h5m8 0h5M3 14h5m8 0h5"/>`)
	iconAdd     = editorIcon(`<path d="M12 5v14M5 12h14"/>`)
	iconRemove  = editorIcon(`<path d="M5 7h14m-9-3h4m-7 3 1 13h8l1-13M10 10v6m4-6v6"/>`)
	iconOpen    = editorIcon(`<path d="M3.5 7.5A2.5 2.5 0 0 1 6 5h3.8l2 2H18a2.5 2.5 0 0 1 2.5 2.5v1.2M4 10.7h16.7l-2.2 8H5.2z"/>`)
	iconSave    = editorIcon(`<path d="M5 4h11l3 3v13H5zM8 4v6h8V4M8 20v-6h8v6"/>`)
	iconExport  = editorIcon(`<path d="M12 15V4m-4 4 4-4 4 4M5 13v6h14v-6"/>`)
	iconSliders = editorIcon(`<path d="M4 7h16M4 17h16"/><circle cx="9" cy="7" r="2" fill="currentColor" stroke="none"/><circle cx="15" cy="17" r="2" fill="currentColor" stroke="none"/>`)
	iconCommand = editorIcon(`<circle cx="10.5" cy="10.5" r="5.5"/><path d="m14.5 14.5 5 5M8 9h5M8 12h3"/>`)
)

func iconButton[E ui.BoolValue, P ui.BoolValue](icon *ui.SVG, label string, enabled E, primary P, action func()) ui.Element {
	button := flatAction(label, enabled, action).Style(s.Width(controlHeight))
	button.Children(func() {
		ui.Icon(icon).Style(
			s.Width(18),
			s.Height(18),
			s.TextColor(func() s.Color {
				return actionColor(readBool(enabled)(), readBool(primary)())
			}),
		)
	})
	return button
}

func actionColor(enabled, primary bool) s.Color {
	if !enabled {
		return disabledInk
	}
	if primary {
		return accent
	}
	return ink
}

func flatAction[L ui.StringValue, E ui.BoolValue](label L, enabled E, action func()) ui.Element {
	button := ui.ButtonBase().Role(ui.RoleButton).Label(label).Style(s.Height(controlHeight), s.Radius(controlRadius)).
		FocusRing(true).Disabled(notBool(enabled)).OnClick(action)
	actionFace(button, enabled)
	return button
}

func textAction[L ui.StringValue, E ui.BoolValue](label L, enabled E, action func()) ui.Element {
	button := flatAction(label, enabled, action).Style(
		s.Padding(0, 9),
		s.TextColor(func() s.Color { return actionColor(readBool(enabled)(), false) }),
	)
	button.Children(func() { ui.Text(label).Style(s.FontSize(13), s.SingleLine(true)) })
	return button
}

func exportAction[C ui.BoolValue, A ui.BoolValue](currentEnabled C, allEnabled A, current func(), build func(*ui.Menu)) ui.Element {
	split := ui.SplitButton("")
	split.Group.Label("导出操作").Style(
		s.Height(controlHeight),
		s.Background(func() s.Color {
			if readBool(currentEnabled)() || readBool(allEnabled)() {
				return accent.Alpha(.09)
			}
			return surface
		}),
		s.BorderColor(func() s.Color {
			if readBool(currentEnabled)() || readBool(allEnabled)() {
				return accent.Alpha(.48)
			}
			return border
		}),
		s.BorderWidth(1),
	).Disabled(func() bool { return !readBool(currentEnabled)() && !readBool(allEnabled)() })
	button := split.Button.Label("导出当前素材").Style(s.Padding(0, 12), s.Gap(6)).Disabled(notBool(currentEnabled))
	button.OnClick(current)
	button.Children(func() {
		ui.Icon(iconExport).Style(
			s.Width(18),
			s.Height(18),
			s.TextColor(func() s.Color { return exportInk(readBool(currentEnabled)()) }),
		)
		ui.Text("导出").Style(s.FontSize(13), s.FontWeight(600), s.SingleLine(true))
	})
	styleExportSegment(button, currentEnabled)
	arrow := split.Arrow.Label("更多导出操作").Style(s.Width(30), s.Padding(0, 0)).Disabled(notBool(allEnabled))
	styleExportSegment(arrow, allEnabled)
	arrow.Menu(build)
	return split.Group
}

func styleExportSegment[E ui.BoolValue](button ui.Element, enabled E) {
	button.Style(
		s.Background(s.Transparent),
		s.Cursor(func() s.CursorShape {
			if readBool(enabled)() {
				return s.CursorPointer
			}
			return s.CursorDefault
		}),
		s.Hover(s.Background(accent.Alpha(.10))),
		s.Pressed(s.Background(accent.Alpha(.18))),
		s.TextColor(func() s.Color { return exportInk(readBool(enabled)()) }),
		ui.Animate(&ui.Transition{
			Animation: ui.Animation{Duration: hoverDuration, Ease: ui.EaseOut},
			Colors:    true,
		}),
	)
}

func exportInk(enabled bool) s.Color {
	if !enabled {
		return disabledInk
	}
	return accent
}

func primaryAction[E ui.BoolValue](label string, enabled E, action func()) ui.Element {
	button := ui.ButtonBase().Role(ui.RoleButton).Label(label).Style(
		s.Height(controlHeight), s.Radius(controlRadius), s.Padding(0, railInset),
		s.Cursor(func() s.CursorShape {
			if readBool(enabled)() {
				return s.CursorPointer
			}
			return s.CursorDefault
		}),
		s.Background(func() s.Color {
			if readBool(enabled)() {
				return accent
			}
			return rail
		}),
		s.TextColor(func() s.Color {
			if readBool(enabled)() {
				return worktop
			}
			return disabledInk
		}),
		s.Hover(s.Background(accentHover)),
		s.Pressed(s.Background(accentPressed)),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: hoverDuration, Ease: ui.EaseOut}, Colors: true}),
	).FocusRing(true).Disabled(notBool(enabled)).OnClick(action)
	button.Children(func() { ui.Text(label).Style(s.FontSize(13), s.FontWeight(600), s.SingleLine(true)) })
	return button
}

func actionFace[E ui.BoolValue](e ui.Element, enabled E) {
	e.Style(
		s.Cursor(func() s.CursorShape {
			if readBool(enabled)() {
				return s.CursorPointer
			}
			return s.CursorDefault
		}),
		s.Hover(s.Background(hoverFace)),
		s.Pressed(s.Background(pressedFace)),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: hoverDuration, Ease: ui.EaseOut}, Colors: true}),
	)
}

func tabStrip[E ui.BoolValue](label string, selected *ui.Signal[int], labels []string, fixedWidth bool, enabled E, change func(int)) ui.Element {
	tabs := ui.SegmentedBase(selected)
	segmentWidth := float32(58)
	if !fixedWidth {
		segmentWidth = 0
		for _, text := range labels {
			w := ui.ShapeText(text, s.Of(s.FontSize(12)), 0).Width
			segmentWidth = max(segmentWidth, w+22)
		}
	}
	duration := switchDuration
	if ui.Current().Preferences().ReduceMotion {
		duration = 0
	}
	at := ui.AnimateTo(func() float32 { return float32(selected.Get()) }, ui.Animation{Duration: duration, Ease: ui.EaseOut})
	gap := float32(controlGap)
	inset := gap + 1
	width := segmentWidth*float32(len(labels)) + gap*float32(max(0, len(labels)-1)) + inset*2
	tabs.Group.Label(label).Style(
		s.Width(width), s.Height(30), s.Padding(controlGap), s.Gap(controlGap), s.Align(s.Center), s.Radius(controlRadius),
		s.Background(s.Transparent), s.BorderColor(border), s.BorderWidth(1),
	).Disabled(notBool(enabled))
	enabledNow := false
	tabs.Group.Draw(func(p *ui.Painter, r ui.Rect) {
		if !enabledNow {
			return
		}
		capsule := ui.Rect{X: r.X + inset + at.Peek()*(segmentWidth+gap), Y: r.Y + inset, W: segmentWidth, H: r.H - inset*2}
		p.Fill(capsule, raised, controlRadius-inset)
	})
	ui.Effect(func() {
		enabledNow = readBool(enabled)()
		at.Get()
		tabs.Group.Repaint()
	})
	tabs.Group.Children(func() {
		for i, text := range labels {
			tab := tabs.Segment().Label(text).Style(
				s.Width(segmentWidth), s.Height(24), s.Radius(controlRadius-inset), s.Align(s.Center), s.Justify(s.Center),
				s.Hover(s.Background(hoverFace)), s.Pressed(s.Background(pressedFace)),
			).FocusRing(true).Disabled(notBool(enabled))
			active := func() bool { return selected.Get() == i }
			tab.Children(func() {
				ui.Text(text).Style(s.Dynamic(func() s.Attr {
					color, weight := muted, 400
					switch {
					case active():
						color, weight = accent, 600
					case !readBool(enabled)():
						color = disabledInk
					}
					return s.Of(s.FontSize(12), s.FontWeight(s.Weight(weight)), s.TextColor(color), s.SingleLine(true))
				}))
			})
		}
	})
	started := false
	ui.Watch(selected.Get, func(value, previous int) {
		if started && value != previous {
			change(value)
		}
		started = true
	})
	return tabs.Group
}
