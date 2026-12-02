package main

import (
	"runtime"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"
)

func commandPaletteModifier() ui.Modifiers {
	if runtime.GOOS == "darwin" {
		return ui.Cmd
	}
	return ui.Alt
}

func (a *app) openCommands() {
	if a.closing || a.picking || len(a.refilter) != 0 || a.waveDrag.kind != waveIdle || a.overviewDrag.active {
		return
	}
	a.commands.Label = "命令面板"
	a.commands.Placeholder = "搜索命令"
	a.commands.EmptyText = "没有匹配的命令"
	a.commands.Open = true
}

type paletteAction struct {
	item command.Item
	run  func()
}

func (a *app) paletteActions() []paletteAction {
	item := a.selected
	busy := a.busy() || a.closing
	canSave := a.canSaveProject()
	canEdit := !busy && item != nil && item.info.Duration > 0
	_, hasSelection := a.timelineSelection(item)
	playLabel := "播放"
	if a.player != nil && a.player.Playing() {
		playLabel = "暂停"
	}
	modeLabel := "切换到原始试听"
	if a.originalPreview {
		modeLabel = "切换到过滤后试听"
	}
	add := func(id, title, keywords string, enabled bool, mods ui.Modifiers, key ui.Key, run func()) paletteAction {
		return paletteAction{command.Item{
			ID: id, Title: title, Keywords: keywords, Disabled: !enabled,
			Shortcut: command.Shortcut{Mods: mods, Key: key},
		}, run}
	}
	return []paletteAction{
		add("open", "打开项目", "open project", !busy, ui.Cmd|ui.Shift, ui.KeyO, a.chooseOpenProject),
		add("add", "添加音视频", "导入 素材 import media", !busy, ui.Cmd, ui.KeyO, a.chooseFiles),
		add("save", "保存项目", "save project", canSave, ui.Cmd, ui.KeyS, func() { a.chooseSaveProject(nil) }),
		add("save-as", "另存为…", "保存项目 副本 save as", canSave, ui.Cmd|ui.Shift, ui.KeyS, func() { a.chooseNewProjectPath(nil) }),
		add("play", playLabel, "试听 播放 暂停 play pause", a.previewPlayable(), 0, ui.KeySpace, a.togglePlay),
		add("stop", "停止", "回到开头 stop rewind", a.previewControlsReady(), 0, 0, a.stopPreviewAndRewind),
		add("mode", modeLabel, "原始 过滤后 切换 试听 preview", canEdit, 0, 0, func() { a.setPreviewMode(!a.originalPreview) }),
		add("undo", "撤销", "undo", canEdit && item.history.CanUndo(), ui.Cmd, ui.KeyZ, func() { a.history(false) }),
		add("redo", "重做", "redo", canEdit && item.history.CanRedo(), ui.Cmd|ui.Shift, ui.KeyZ, func() { a.history(true) }),
		add("invert", "反转短段", "反转 短段 invert", canEdit && a.position < item.info.Duration, 0, 0, a.invertAtPlayhead),
		add("sample", "采集游标处音量", "采集 音量 阈值 sample threshold", canEdit && len(item.peaks) > 0, 0, 0, a.sampleThreshold),
		add("filter", a.refilterLabel(), "重新过滤 应用设置 静音 filter", !busy && item != nil, 0, 0, func() { a.requestFilter([]*asset{item}) }),
		add("export-current", "导出当前素材…", "导出 当前 素材 export", !busy && a.canExportCurrent(), 0, 0, a.chooseExportCurrent),
		add("export-all", a.exportAllLabel()+"…", "导出 全部素材 export all", !busy && a.canExport(), 0, 0, a.chooseExportAll),
		add("export-selection", "导出原始选区…", "导出 选区 原始选区 export selection", !busy && hasSelection && !item.offline && item.issue == "", 0, 0, a.chooseSelectionExport),
	}
}

func (a *app) commandPalette(c *ui.Context) {
	var items []command.Item
	if a.commands.Open {
		// Match Mygo's command row height so keyboard scrolling stays aligned to whole rows.
		rowHeight := max(float32(48), c.Theme().FontSize*1.5+28)
		a.commands.Height = 6 * rowHeight
		actions := a.paletteActions()
		items = make([]command.Item, len(actions))
		for i, action := range actions {
			items[i] = action.item
		}
	}
	if id, chosen := command.Palette(c, &a.commands, items); chosen {
		for _, action := range a.paletteActions() {
			if action.item.ID == id && !action.item.Disabled {
				action.run()
				break
			}
		}
	}
}
