package main

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"silencecut/internal/timeline"
)

const (
	workspaceInset   = 20
	railInset        = 14
	sideWidth        = 216
	settingsWidth    = 272
	sectionGap       = 12
	controlHeight    = 34
	controlGap       = 2
	controlRadius    = 8
	surfaceRadius    = 12
	overlayRadius    = 16
	topBarHeight     = 46
	hoverDuration    = 100 * time.Millisecond
	switchDuration   = 160 * time.Millisecond
	pressDuration    = 180 * time.Millisecond
	revealDuration   = 180 * time.Millisecond
	closeDuration    = 120 * time.Millisecond
	windowBackground = "#161A1C"
)

var (
	worktop       = s.Hex(windowBackground)
	rail          = s.Hex("#1A1F21")
	surface       = s.Hex("#202527")
	raised        = s.Hex("#262C2E")
	border        = s.Hex("#34383B")
	ink           = s.Hex("#F3F1EA")
	muted         = s.Hex("#A9B0B3")
	subtle        = s.Hex("#8D9599")
	disabledInk   = s.Hex("#6F767A")
	accent        = s.Hex("#F3BD66")
	accentHover   = s.Hex("#F8CE88")
	accentPressed = s.Hex("#DDA552")
	hoverFace     = s.Hex("#24292B")
	pressedFace   = s.Hex("#2D3335")
	screen        = s.Hex("#111416")
	waveBack      = s.Hex("#1E2325")
	waveKeep      = s.Hex("#22302C")
	waveRemove    = s.Hex("#342427")
	waveSelection = s.Hex("#D4DDD8")
)

var appTheme = func() *ui.Theme {
	theme := ui.DarkTheme()
	theme.Background = worktop
	theme.Surface, theme.SurfaceHover, theme.SurfacePressed = rail, hoverFace, pressedFace
	theme.Border, theme.Text, theme.TextMuted = border, ink, muted
	theme.Accent, theme.AccentHover, theme.AccentPressed = accent, accentHover, accentPressed
	theme.AccentText = worktop
	theme.InactiveAccent, theme.Focus, theme.Danger = accent, accent, waveRemovedInk
	theme.Radius = controlRadius
	return theme
}()

var (
	fadeAnimation   = ui.Animation{Duration: hoverDuration, Ease: ui.EaseOut, NonMotion: true}
	switchAnimation = ui.Animation{Duration: switchDuration, Ease: ui.EaseOut}
	pressAnimation  = ui.Animation{Spring: ui.SpringOptions{Duration: pressDuration, Bounce: .08}}
	revealAnimation = ui.Animation{Duration: revealDuration, Ease: ui.EaseOut}
	actionMotion    = &ui.Transition{Animation: pressAnimation, Colors: true, Pose: true}
	colorMotion     = &ui.Transition{Animation: fadeAnimation, Colors: true}
	opacityMotion   = &ui.Transition{Animation: fadeAnimation, Opacity: true}
	statusMotion    = &ui.Transition{Animation: switchAnimation, Colors: true, Opacity: true, Pose: true, ExitDuration: closeDuration}
	presenceMotion  = &ui.Transition{
		Animation: revealAnimation, Colors: true, Opacity: true, Pose: true,
		ExitDuration: closeDuration, ExitEase: ui.EaseIn,
	}
	layoutMotion = &ui.Transition{
		Animation: revealAnimation, Colors: true, Opacity: true, Pose: true, Position: true,
		ExitDuration: closeDuration, ExitEase: ui.EaseIn,
	}
	branchMotion = &ui.Transition{Animation: revealAnimation, Colors: true, Opacity: true, Pose: true}
)

func actionTransition() *ui.Transition {
	return actionMotion
}

func presenceTransition() *ui.Transition {
	return presenceMotion
}

func layoutTransition() *ui.Transition {
	return layoutMotion
}

func branchTransition() *ui.Transition {
	return branchMotion
}

func (a *app) view() {
	a.ensureUI()
	c := ui.Current()
	a.ui.ctx = c
	c.SetTheme(appTheme)
	a.kickTimers()

	ui.Shortcut(0, ui.KeyEscape, func() {
		switch {
		case a.waveDrag.kind != waveIdle:
			a.cancelWave()
		case a.overviewDrag.active:
			a.cancelOverview()
		case a.waveFocused && a.selection.End > a.selection.Start:
			a.selection = timeline.Span{}
			a.touch()
		}
	})
	shortcut := func(mods ui.Modifiers, key ui.Key, fn func()) {
		ui.Shortcut(mods, key, func() {
			if !a.commands.Open.Peek() {
				fn()
			}
		})
	}
	shortcut(0, ui.KeySpace, a.togglePlay)
	mod := ui.Cmd
	shortcut(mod, ui.KeyO, a.chooseFiles)
	shortcut(mod|ui.Shift, ui.KeyO, a.chooseOpenProject)
	shortcut(mod, ui.KeyS, func() { a.chooseSaveProject(nil) })
	shortcut(mod|ui.Shift, ui.KeyS, func() { a.chooseNewProjectPath(nil) })
	shortcut(mod, ui.KeyZ, func() { a.history(false) })
	shortcut(mod|ui.Shift, ui.KeyZ, func() { a.history(true) })
	shortcut(commandPaletteModifier(), ui.KeySlash, a.openCommands)

	root := ui.Column().Key("workspace").Style(s.Width(s.Fill), s.Height(s.Fill), s.Dynamic(func() s.Attr {
		if c.Vibrancy().Get() {
			return s.Background(s.Transparent)
		}
		return s.Background(worktop)
	}))
	drop := transfer.DropOptions{Formats: []transfer.Format{transfer.FileList, transfer.URIList}, Operations: transfer.Copy}
	root.OnDataDragOver(func(_ transfer.Offer, over bool) {
		a.ui.dragActive.Set(over && !a.busy())
	})
	root.OnDataDrop(drop, func(event transfer.Drop) {
		a.ui.dragActive.Set(false)
		if a.busy() {
			return
		}
		files, err := event.Data.Files()
		switch {
		case err != nil:
			a.notice(err.Error())
		case len(files) == 0:
			a.notice("请拖入本地音视频文件")
		default:
			a.add(files)
		}
		a.touch()
	})
	root.Children(func() {
		a.toolbar()
		a.workspace()
		ui.Show(a.ui.dragActive, a.dropOverlay)
	})
	a.confirmRefilter()
	a.commandPalette()
	a.syncPreviewThumbBar()
}

func (a *app) workspace() {
	ui.Row().Key("workspace-body").Style(s.Grow(1), s.MinHeight(0), s.Align(s.Stretch)).Children(func() {
		a.library()
		ui.Divider()
		a.editor()
	})
}

func (a *app) toolbar() {
	layer := ui.Box().Key("topbar-layer").Style(s.Height(0), s.NoShrink(true), s.ZIndex(1))
	layer.Children(func() { a.topbar() })
}

func (a *app) topbar() {
	c := ui.Current()
	bar := c.TitleBar()
	topbar := ui.Row().Key("topbar").Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Height(topBarHeight), s.Align(s.Stretch)).DragWindow()
	topbar.Children(func() {
		ui.Row().Key("topbar-project").Style(
			s.Width(sideWidth), s.NoShrink(true), s.Height(topBarHeight), s.Gap(8), s.Align(s.Center),
			s.Dynamic(func() s.Attr {
				return s.Padding(0, railInset, 0, float32(workspaceInset)+bar.Get().Left)
			}),
		).Children(func() {
			ui.Image(appIcon).Style(s.Width(22), s.Height(22), s.NoShrink(true))
			ui.Show(bound(a, func() bool { return a.projectDirty }), func() {
				ui.Row().Style(
					s.Grow(1), s.MinWidth(0), s.Align(s.Center),
					s.Enter(s.Opacity(0), s.X(2)), s.Exit(s.Opacity(0), s.X(2)),
					ui.Animate(presenceTransition()),
				).Children(func() {
					ui.Spacer()
					ui.Text("未保存").Style(s.FontSize(11), s.TextColor(subtle), s.NoShrink(true))
				})
			})
		})
		ui.Row().Key("topbar-command").Style(
			s.Grow(1), s.MinWidth(0), s.Height(topBarHeight), s.Gap(8), s.Align(s.Center),
			s.Dynamic(func() s.Attr {
				return s.Padding(0, float32(workspaceInset)+bar.Get().Right, 0, railInset)
			}),
		).Children(func() {
			ui.Row().Style(s.Gap(1), s.NoShrink(true)).Children(func() {
				iconButton(iconOpen, "打开项目", bound(a, func() bool { return !a.busy() }), false, a.chooseOpenProject)
				save := iconButton(iconSave, "保存项目", bound(a, a.canSaveProject), false, func() { a.chooseSaveProject(nil) }).
					Description("保存项目；Ctrl/Cmd+Shift+S 另存为")
				save.ContextMenu(func(m *ui.Menu) {
					m.Item("另存为…").Disabled(!a.canSaveProject()).OnClick(func() { a.chooseNewProjectPath(nil) })
				})
				iconButton(iconCommand, "命令面板", bound(a, func() bool { return !a.picking }), false, a.openCommands).
					Description("Alt+/（macOS 为 ⌘/）")
			})
			ui.Spacer()
			button := iconButton(iconSliders, "过滤设置", true, a.ui.settingsOpen, func() {
				a.ui.settingsOpen.Set(!a.ui.settingsOpen.Peek())
				a.touch()
			}).AccessSelected(a.ui.settingsOpen)
			button.HasPopup(ui.PopupDialog).Expanded(a.ui.settingsOpen)
			ui.PopoverBase(button, a.ui.settingsOpen, func(panel ui.Element) {
				panel.Style(
					s.Width(settingsWidth), s.Radius(surfaceRadius), s.BorderColor(border), s.BorderWidth(1),
					s.Padding(railInset), s.Gap(sectionGap), s.Background(surface),
					s.Enter(s.Y(-4), s.Opacity(0)), s.Exit(s.Y(-4), s.Opacity(0)),
					ui.Animate(&ui.Transition{
						Animation: revealAnimation, Colors: true, Opacity: true, Pose: true,
						ExitDuration: closeDuration, ExitEase: ui.EaseIn, Flip: true,
					}),
				).Label("过滤设置").Focusable().AutoFocus()
				a.controls(panel)
			}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 4})
			exportAction(bound(a, func() bool { return !a.busy() && a.canExportCurrent() }), bound(a, func() bool { return !a.busy() && a.canExport() }), a.chooseExportCurrent,
				func(m *ui.Menu) {
					m.Item(a.exportAllLabel() + "…").Disabled(a.busy() || !a.canExport()).OnClick(a.chooseExportAll)
				})
		})
	})
}

func (a *app) dropOverlay() {
	ui.Box().Key("drop-overlay").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
		s.Background(screen.Alpha(.76)), s.ZIndex(2), s.Align(s.Center), s.Justify(s.Center),
		s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)),
		ui.Animate(presenceMotion),
	).PassThrough(true).Children(func() {
		ui.Column().Style(
			s.Width(390), s.Padding(26), s.Gap(10), s.Align(s.Center), s.Justify(s.Center),
			s.Radius(overlayRadius), s.Background(raised), s.BorderColor(accent), s.BorderWidth(1),
			s.Enter(s.Opacity(0), s.Scale(.98), s.Y(4)), s.Exit(s.Opacity(0), s.Scale(.985), s.Y(2)),
			ui.Animate(presenceTransition()),
		).PassThrough(true).Children(func() {
			ui.Icon(iconAdd).Style(s.Width(28), s.Height(28), s.TextColor(accent))
			ui.Text("松开以添加音视频").Style(s.FontSize(18), s.FontWeight(600))
			ui.Text("文件会加入当前工作区").Style(s.FontSize(12), s.TextColor(subtle))
		})
	})
}

func (a *app) library() {
	c := ui.Current()
	panel := ui.Column().Key("library").Style(s.Width(sideWidth), s.NoShrink(true), s.Overflow(s.Clip), s.Padding(topBarHeight+4, railInset, railInset, railInset), s.Gap(8))
	panel.Style(s.Dynamic(func() s.Attr {
		if a.ui.dragActive.Get() {
			return s.Background(hoverFace.Alpha(.72))
		}
		if c.Vibrancy().Get() {
			return s.Background(s.Transparent)
		}
		return s.Background(rail)
	}))
	panel.Style(ui.Animate(colorMotion))
	dragBorder := ui.AnimateColorTo(func() s.Color {
		if a.ui.dragActive.Get() {
			return accent
		}
		return accent.Alpha(0)
	}, fadeAnimation)
	panel.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Border(r, dragBorder.Peek(), 2, 0)
	})
	ui.Effect(func() {
		dragBorder.Get()
		panel.Repaint()
	})
	panel.Children(func() {
		ui.Row().Style(s.Height(34), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text("素材").Style(s.FontSize(15), s.FontWeight(600))
			ui.Show(bound(a, func() bool { return len(a.assets) > 0 }), func() {
				ui.Text(bound(a, func() string { return strconv.Itoa(len(a.assets)) })).
					Style(s.TextColor(subtle), s.FontSize(11), s.FontFeatures("tnum")).
					ContentTransition(ui.ContentTransition{Numeric: true, Animation: switchAnimation})
			})
			ui.Spacer()
			iconButton(iconRemove, "从列表移除", bound(a, func() bool { return a.selected != nil && !a.busy() }), false, a.removeSelected)
			iconButton(iconAdd, "添加音视频…", bound(a, func() bool { return !a.busy() }), true, a.chooseFiles)
		})
		ui.ScrollView().Key("assets").Style(s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.Gap(2)).Children(func() {
				ui.For(a.ui.assets, func(item *asset) *asset {
					return item
				}, a.assetRow)
			})
		})
	})
}

// Preserve the take number and extension when similar names are truncated.
func assetEllipsis(name string) string {
	runes := []rune(name)
	if len(runes) <= 8 {
		return "…"
	}
	return "…" + string(runes[len(runes)-7:])
}

func (a *app) assetRow(item *asset) {
	row := ui.Row().Style(
		s.Height(52), s.Gap(8), s.Align(s.Center), s.Padding(0, 8), s.Radius(controlRadius), s.Cursor(s.CursorPointer),
		s.Hover(s.Background(hoverFace)), s.Pressed(s.Background(pressedFace), s.Scale(.995)),
		s.Enter(s.Collapse(true), s.Opacity(0), s.Y(4), s.Scale(.99)),
		s.Exit(s.Collapse(true), s.Opacity(0), s.Y(-3), s.Scale(.995)),
		ui.Animate(layoutTransition()),
	).Focusable().FocusRing(true).Label(item.name).Description(bound(a, func() string {
		if detail := assetErrorText(item); detail != "" {
			return item.path + "\n" + detail
		}
		return item.path
	})).
		OnClick(func() { a.selectAsset(item) }).
		ContextMenu(a.assetMenu(item))
	row.Style(s.Background(func() s.Color {
		a.ui.rev.Get()
		if a.selected == item {
			return surface
		}
		return s.Transparent
	})).AccessSelected(bound(a, func() bool { return a.selected == item }))
	row.OnShortcut(0, ui.KeyEnter, func() { a.selectAsset(item) })
	row.Children(func() {
		ui.Box().Style(
			s.Position(s.Absolute), s.Left(0), s.Top(10), s.Width(2), s.Height(32),
			s.Radius(1), s.Background(accent),
			s.Opacity(func() float32 {
				a.ui.rev.Get()
				if a.selected == item {
					return 1
				}
				return 0
			}),
			ui.Animate(opacityMotion),
		)
		ui.Icon(func() *ui.SVG {
			a.ui.rev.Get()
			if item.info.Video {
				return iconVideo
			}
			return iconAudio
		}).Style(s.Width(17), s.Height(17), s.NoShrink(true), s.TextColor(subtle)).
			ContentTransition(ui.ContentTransition{Animation: switchAnimation})
		ui.Column().Style(s.MinWidth(0), s.Grow(1), s.Gap(3)).Children(func() {
			ui.Text(item.name).Style(s.SingleLine(true), s.Ellipsis(assetEllipsis(item.name)), s.FontSize(13), s.FontWeight(500))
			ui.DynamicOn(func() [2]string {
				a.ui.rev.Get()
				switch {
				case item.analyzing:
					return [2]string{"busy", "正在过滤…"}
				case item.issue != "":
					return [2]string{"issue", item.issue}
				case item.exportIssue != "":
					return [2]string{"export-issue", "导出失败 · " + item.exportIssue}
				case item.info.Duration > 0:
					return [2]string{"duration", clock(item.info.Duration)}
				default:
					return [2]string{"pending", "待分析"}
				}
			}, func(status [2]string) {
				color := subtle
				if status[0] == "issue" || status[0] == "export-issue" {
					color = waveRemovedInk
				}
				ui.Text(status[1]).Style(
					s.SingleLine(true), s.Ellipsis("…"), s.FontSize(11), s.TextColor(color), s.FontFeatures("tnum"),
					s.Enter(s.Opacity(0), s.Y(1)), s.Exit(s.Opacity(0), s.Y(-1)),
					ui.Animate(statusMotion),
				)
			})
		})
	})
}

func (a *app) assetMenu(item *asset) func(*ui.Menu) {
	return func(m *ui.Menu) {
		a.selectAsset(item)
		busy := a.busy()
		errorItem := func() {
			if assetErrorText(item) == "" {
				return
			}
			m.Item("查看错误详情…").Disabled(busy).OnClick(func() { a.showAssetError(item) })
		}
		if item.pendingLoad {
			a.assetPathItems(m, item)
			errorItem()
			m.Separator()
			m.Item("从列表移除").Disabled(busy).OnClick(func() { a.removeAsset(item) })
			return
		}
		if item.offline {
			m.Item("重新定位…").Disabled(busy).OnClick(func() { a.relinkProjectSource(item) })
			errorItem()
			m.Separator()
			m.Item("从列表移除").Disabled(busy).OnClick(func() { a.removeAsset(item) })
			return
		}
		a.assetPathItems(m, item)
		errorItem()
		m.Separator()
		m.Item("重新过滤").Disabled(busy).OnClick(func() { a.requestFilter([]*asset{item}) })
		m.Separator()
		m.Item("从列表移除").Disabled(busy).OnClick(func() { a.removeAsset(item) })
	}
}

func (a *app) assetPathItems(m *ui.Menu, item *asset) {
	m.Item("在文件夹中显示").OnClick(func() { mygo.Shell.ShowItemInFolder(item.path) })
	m.Item("复制路径").OnClick(func() {
		mygo.Clipboard.WriteText(item.path)
		a.notice("已复制素材路径")
		a.touch()
	})
}

func (a *app) editor() {
	editor := ui.Column().Key("editor").Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Background(worktop), s.Padding(topBarHeight+4, workspaceInset, 16, workspaceInset), s.Gap(sectionGap))
	editor.Children(func() {
		a.activity()
		ui.DynamicOn(a.ui.selectedRev.Get, func(uint64) {
			item := a.selected
			if item == nil {
				a.emptyEditor()
				return
			}
			ui.Row().Style(s.Height(30), s.Align(s.Center), s.Gap(10)).Children(func() {
				glyph := iconAudio
				if item.info.Video {
					glyph = iconVideo
				}
				ui.Icon(glyph).Style(s.Width(17), s.Height(17), s.TextColor(subtle), s.NoShrink(true))
				ui.Text(item.name).Style(s.FontSize(18), s.FontWeight(600), s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis(assetEllipsis(item.name)))
				switch {
				case item.offline && !item.pendingLoad:
					textAction("重新定位…", bound(a, func() bool { return !a.busy() }), func() { a.relinkProjectSource(item) })
				case item.info.Video:
					ui.Textf("%d × %d", item.info.Width, item.info.Height).Style(s.FontSize(12), s.TextColor(subtle), s.FontFeatures("tnum"))
				case item.info.Rate > 0:
					ui.Textf("%g kHz · %d 声道", float64(item.info.Rate)/1000, item.info.Channels).Style(s.FontSize(12), s.TextColor(subtle))
				}
			})
			a.previewTrackNotice(item)
			a.timeline()
		})
	})
}

func (a *app) previewTrackNotice(item *asset) {
	visible := bound(a, func() bool {
		return item != nil && item.info.Video && (a.previewWarning != "" || a.previewAudioOnly)
	})
	ui.Show(visible, func() {
		ui.Row().Key("preview-track-notice").Style(
			s.Height(26), s.Align(s.Center), s.Gap(8),
			s.Enter(s.Collapse(true), s.Opacity(0), s.Y(-2)), s.Exit(s.Collapse(true), s.Opacity(0), s.Y(-2)),
			ui.Animate(layoutTransition()),
		).Children(func() {
			message := bound(a, func() string {
				if a.previewAudioOnly {
					return "正在仅试听项目所选音轨"
				}
				return a.previewWarning
			})
			action := bound(a, func() string {
				if a.previewAudioOnly {
					return "返回视频预览"
				}
				return "仅试听所选音轨"
			})
			ui.Text(message).Style(s.FontSize(12), s.TextColor(muted), s.Grow(1), s.SingleLine(true), s.Ellipsis("…")).
				ContentTransition(ui.ContentTransition{Animation: switchAnimation})
			textAction(action, bound(a, func() bool { return !a.busy() }), a.togglePreviewAudioOnly)
		})
	})
}

func (a *app) emptyEditor() {
	ui.Column().Key("empty-workspace").Style(
		s.Grow(1), s.MinHeight(0), s.Align(s.Center), s.Justify(s.Center),
		s.Enter(s.Opacity(0), s.Scale(.995)), s.Exit(s.Opacity(0), s.Scale(.995)),
		ui.Animate(presenceTransition()),
	).Children(func() {
		drop := ui.Column().Style(s.Width(470), s.Padding(24), s.Gap(12), s.Align(s.Center), s.Justify(s.Center), s.Radius(overlayRadius), s.BorderWidth(1), s.Dynamic(func() s.Attr {
			if a.ui.dragActive.Get() {
				return s.Of(s.Background(raised), s.BorderColor(accent))
			}
			return s.Of(s.Background(surface), s.BorderColor(border))
		}), ui.Animate(colorMotion))
		drop.Children(func() {
			ui.Icon(iconAudio).Style(
				s.Width(32), s.Height(32), s.TextColor(accent),
				s.Y(func() float32 {
					if a.ui.dragActive.Get() {
						return -2
					}
					return 0
				}),
				ui.Animate(&ui.Transition{Animation: switchAnimation, Colors: true, Pose: true}),
			)
			ui.Text("拖入音视频").Style(s.FontSize(24), s.FontWeight(600))
			ui.Text("音频和视频会在本机完成过滤与处理").Style(s.FontSize(13), s.TextColor(muted), s.TextAlign(s.Center))
			primaryAction("选择音视频…", bound(a, func() bool { return !a.busy() }), a.chooseFiles).Style(s.Margin(4, 0, 0, 0))
		})
	})
}

func (a *app) previewFeedback(item *asset) {
	ui.Dynamic(func() {
		a.ui.rev.Get()
		if a.previewIssue == "" {
			message := "正在打开原片…"
			if a.filteredVideo != nil && a.filteredVideo.bitmap != nil {
				message = "正在定位视频…"
			}
			ui.Text(message).Style(s.FontSize(12), s.TextColor(muted)).Role(ui.RoleStatus)
			return
		}
		ui.Column().Style(s.Padding(railInset), s.Gap(8), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			ui.Text(a.previewIssue).Style(s.FontSize(12), s.TextColor(waveRemovedInk), s.SingleLine(true), s.Ellipsis("…"))
			textAction("重试预览", bound(a, func() bool { return !a.busy() }), func() {
				a.closePreview()
				a.openPreview(item)
				a.touch()
			})
		})
	})
}

func (a *app) controls(panel ui.Element) {
	panel.Style(s.MinHeight(0), s.Padding(railInset), s.Gap(sectionGap), s.Background(surface))
	panel.Children(func() {
		ui.Row().Style(s.Height(34), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(iconSliders).Style(s.Width(17), s.Height(17), s.TextColor(subtle))
			ui.Text("过滤设置").Style(s.FontSize(15), s.FontWeight(600))
		})
		tabStrip("剪辑节奏", a.ui.preset, presets, false, bound(a, func() bool { return !a.busy() }), func(index int) {
			a.opts.preset = presets[max(0, min(index, len(presets)-1))]
			a.markProject()
			a.touch()
		})
		ui.Checkbox(a.ui.ends, "仅修剪首尾").Style(s.NoShrink(true)).Disabled(bound(a, func() bool { return a.busy() })).OnChange(func() {
			a.opts.ends = a.ui.ends.Peek()
			a.markProject()
			a.touch()
		})
		ui.Divider()
		ui.Show(bound(a, func() bool { return a.opts.preset == "自定义" }), func() {
			ui.Column().Style(
				s.Gap(sectionGap),
				s.Enter(s.Opacity(0), s.Y(-2)),
				ui.Animate(branchTransition()),
			).Children(func() {
				field := func(label, key string, value *ui.Signal[string], issue func() string) {
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.Row().Style(s.Gap(5), s.Align(s.Center)).Children(func() {
							ui.Text(label).Style(s.Grow(1), s.FontSize(12), s.TextColor(muted))
							ui.TextInput(value).Key(key).Style(s.Width(68)).Label(label).Disabled(bound(a, func() bool { return a.busy() })).
								Invalid(bound(a, func() bool { return a.validateSettings && issue() != "" })).
								ErrorMessage(ui.Text(bound(a, func() string { return issue() })).Style(s.FontSize(11), s.TextColor(waveRemovedInk))).
								OnChange(func() {
									a.opts.level, a.opts.before, a.opts.after = a.ui.level.Peek(), a.ui.before.Peek(), a.ui.after.Peek()
									a.markProject()
									a.touch()
								})
						})
					})
				}
				field("静音阈值 (dB)", "threshold", a.ui.level, func() string { _, issues := a.opts.custom(); return issues[0] })
				field("片段前留白 (秒)", "padding-before", a.ui.before, func() string { _, issues := a.opts.custom(); return issues[1] })
				field("片段后留白 (秒)", "padding-after", a.ui.after, func() string { _, issues := a.opts.custom(); return issues[2] })
			})
		}, func() {
			ui.Column().Style(
				s.Gap(sectionGap),
				s.Enter(s.Opacity(0), s.Y(-2)),
				ui.Animate(branchTransition()),
			).Children(func() {
				settings, _ := a.opts.settings(0)
				settingValue("最短停顿", bound(a, func() string { return fmt.Sprintf("%d 毫秒", settings.MinPause/1000) }))
				settingValue("前 / 后留白", bound(a, func() string { return fmt.Sprintf("%d / %d 毫秒", settings.Before/1000, settings.After/1000) }))
			})
		})
		ui.Divider()
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			textAction(bound(a, a.refilterLabel), bound(a, func() bool { return a.selected != nil && !a.busy() }), func() {
				a.requestFilter([]*asset{a.selected})
			})
			textAction("应用到全部", bound(a, func() bool {
				return len(a.assets) > 1 && !a.busy() && !slices.ContainsFunc(a.assets, func(item *asset) bool { return item.pendingLoad })
			}), func() { a.requestFilter(a.assets) })
		})
	})
}

func (a *app) refilterLabel() string {
	if item := a.selected; item != nil && len(item.history.Clips) > 0 && !a.busy() {
		settings, err := a.opts.settings(item.automatic)
		if err != nil || settings != item.settings {
			return "应用设置"
		}
	}
	return "重新过滤"
}

func (a *app) confirmRefilter() {
	ui.DialogBase(a.ui.confirmRefilter, func(back, panel ui.Element) {
		back.Style(s.Background(screen.Alpha(.64)))
		panel.Style(
			s.Width(360), s.Padding(24), s.Gap(sectionGap), s.Radius(overlayRadius), s.Background(raised), s.BorderColor(border), s.BorderWidth(1),
			s.Enter(s.Scale(.98), s.Opacity(0)), s.Exit(s.Scale(.985), s.Opacity(0)),
			ui.Animate(presenceTransition()),
		).Label("确认重新过滤")
		ui.Text("重新过滤？").Style(s.FontSize(18), s.FontWeight(600))
		ui.Textf("重新过滤会覆盖 %d 个素材的手工编辑。", a.refilterCount).Style(s.FontSize(13))
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Spacer()
			textAction("取消", true, a.clearRefilter).AutoFocus()
			primaryAction("重新过滤", true, func() {
				items := a.refilter
				a.clearRefilter()
				if len(items) > 0 {
					a.filter(items)
				}
			})
		})
	})
	ui.Watch(a.ui.confirmRefilter.Get, func(open, previous bool) {
		if previous && !open {
			a.refilter, a.refilterCount = nil, 0
		}
	})
}

func settingValue[L ui.StringValue, V ui.StringValue](label L, value V) {
	ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
		ui.Text(label).Style(s.FontSize(12), s.TextColor(muted))
		ui.Spacer()
		ui.Text(value).Style(s.FontSize(13), s.FontFeatures("tnum"))
	})
}

func (a *app) sampleThreshold() {
	item := a.selected
	if item == nil || len(item.peaks) == 0 {
		return
	}
	bin := min(int(a.position*int64(item.info.Rate)/timeline.Second/timeline.PeakSamples), len(item.peaks)-1)
	p := item.peaks[bin]
	amplitude := p.Magnitude()
	level := max(-70, 20*math.Log10(amplitude))
	a.opts.preset, a.opts.level = "自定义", strconv.FormatFloat(level, 'f', 1, 64)
	a.ui.preset.Set(indexPreset(a.opts.preset))
	a.ui.level.Set(a.opts.level)
	a.markProject()
	a.touch()
}

func (a *app) editSpan() (timeline.Span, bool) {
	if a.selection.End > a.selection.Start {
		return a.selection, true
	}
	clips := a.selected.history.Clips
	if i := clipAt(clips, min(a.position, a.selected.info.Duration-1)); i < len(clips) {
		return clips[i].Span, true
	}
	return timeline.Span{}, false
}

func (a *app) edit(keep bool) {
	if a.selected == nil || a.busy() {
		return
	}
	if span, ok := a.editSpan(); ok {
		a.stopPlayback()
		a.selected.history.Edit(span, keep)
		a.markProject()
		a.touch()
	}
}

func (a *app) history(redo bool) {
	if a.selected == nil || a.busy() || a.waveDrag.kind != waveIdle || a.overviewDrag.active {
		return
	}
	a.stopPlayback()
	if redo && a.selected.history.CanRedo() {
		a.selected.history.Redo()
	} else if !redo && a.selected.history.CanUndo() {
		a.selected.history.Undo()
	} else {
		return
	}
	a.selected.syncHistoryState()
	a.markProject()
	a.touch()
}

func (a *app) activityVisible() bool {
	return a.cancel != nil || a.sourceJob || a.projectSaving || a.status != "" ||
		a.pendingProject != "" || len(a.pendingAssets) > 0 || a.publishedDir != "" ||
		slices.ContainsFunc(a.assets, func(item *asset) bool { return item.pendingLoad }) ||
		a.errorCount() > 0
}

func (a *app) activity() {
	ui.Show(bound(a, a.activityVisible), func() {
		ui.Column().Key("activity").Style(
			s.Height(controlHeight), s.NoShrink(true),
			s.Enter(s.Opacity(0), s.Y(-2)), s.Exit(s.Collapse(true), s.Opacity(0), s.Y(-2)),
			ui.Animate(layoutTransition()),
		).Children(func() {
			ui.Dynamic(func() {
				a.ui.rev.Get()
				a.activityContent()
			})
		})
	})
}

func (a *app) activityContent() {
	pending := slices.ContainsFunc(a.assets, func(item *asset) bool { return item.pendingLoad })
	errorCount := a.errorCount()
	hasLaunch := a.pendingProject != "" || len(a.pendingAssets) > 0
	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		if a.cancel != nil {
			job := "正在" + a.job
			if a.canceling {
				job = "正在取消" + a.job
			}
			ui.Text(job).Key("job-status").Style(s.FontSize(12)).Role(ui.RoleStatus)
			ui.ProgressBar(func() float64 { return a.progress }).Style(s.Grow(1))
			if hasLaunch {
				ui.Text("已保留系统打开请求").Key("open-notice").Style(s.FontSize(12), s.TextColor(muted)).Role(ui.RoleStatus)
			}
			ui.Textf("%.0f%%", a.progress*100).Style(s.FontSize(12), s.TextColor(muted))
			textAction("取消", !a.canceling, a.cancelJob)
			return
		}
		if a.projectSaving {
			ui.Text("正在保存项目").Key("save-status").Style(s.FontSize(12)).Role(ui.RoleStatus)
			ui.Spacer().Style(s.Grow(1))
			return
		}
		if a.sourceJob {
			job := "正在读取其余素材"
			if a.sourceSelected {
				job = "正在读取项目素材"
			}
			ui.Text(job).Key("source-status").Style(s.FontSize(12)).Role(ui.RoleStatus)
			ui.ProgressBar(func() float64 { return a.sourceProgress }).Style(s.Grow(1))
			ui.Textf("%.0f%%", a.sourceProgress*100).Style(s.FontSize(12), s.TextColor(muted))
			textAction("取消", true, a.cancelProjectSources)
			return
		}
		if a.status != "" {
			ui.Text(a.status).Key("job-status").Style(s.Grow(1), s.FontSize(12), s.TextColor(muted), s.SingleLine(true), s.Ellipsis("…")).Role(ui.RoleStatus)
		} else {
			ui.Spacer().Style(s.Grow(1))
		}
		if pending {
			textAction("继续读取素材", bound(a, func() bool { return !a.busy() && !a.sourceJob }), a.resumeProjectSources)
		}
		if a.pendingProject != "" {
			textAction("打开该项目", bound(a, func() bool { return !a.busy() }), a.openPendingProject)
		}
		if len(a.pendingAssets) > 0 {
			textAction("导入已保留素材", bound(a, func() bool { return !a.busy() }), a.addPendingAssets)
		}
		if errorCount > 0 {
			textAction("查看错误详情", bound(a, func() bool { return !a.busy() }), a.showAllAssetErrors)
		}
		if a.publishedDir != "" {
			textAction("打开导出文件夹", true, func() {
				if err := mygo.Shell.OpenPath(a.publishedDir); err != nil {
					a.notice(err.Error())
					a.touch()
				}
			})
		}
	})
}

func (a *app) expireNoticeOnce() {
	if a.noticeUntil.IsZero() || time.Now().Before(a.noticeUntil) {
		return
	}
	if a.status == a.noticeText {
		a.status = ""
	}
	a.noticeUntil = time.Time{}
	a.noticeText = ""
}

func clock(us int64) string {
	millis := us / 1000
	minutes, seconds := millis/60000, millis/1000%60
	if minutes >= 60 {
		return fmt.Sprintf("%d:%02d:%02d.%03d", minutes/60, minutes%60, seconds, millis%1000)
	}
	return fmt.Sprintf("%02d:%02d.%03d", minutes, seconds, millis%1000)
}
