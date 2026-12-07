package main

import (
	"runtime"
	"strings"
	"unicode"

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
	a.ensureUI()
	a.commands.Label = "命令面板"
	a.commands.Placeholder = "搜索命令"
	a.commands.EmptyText = "没有匹配的命令"
	a.commands.Open.Set(true)
	a.touch()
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

func (a *app) commandPalette() {
	a.ensureUI()
	items := func() []command.Item {
		a.ui.rev.Get()
		if !a.commands.Open.Peek() {
			return nil
		}
		return a.paletteItems()
	}
	command.Palette(&a.commands, items, func(id string) {
		for _, action := range a.paletteActions() {
			if action.item.ID == id && !action.item.Disabled {
				action.run()
				a.touch()
				break
			}
		}
	})
}

// paletteItems keeps the no-results message inside the fixed-height list.
// MyGo otherwise draws it below the list and grows the dialog. The regression
// test compares this matcher with the rows MyGo actually shows.
func (a *app) paletteItems() []command.Item {
	actions := a.paletteActions()
	items := make([]command.Item, len(actions))
	for i, action := range actions {
		items[i] = action.item
	}
	query := strings.TrimSpace(a.commands.Query.Peek())
	if query == "" || paletteMatches(items, query) {
		return items
	}
	empty := a.commands.EmptyText
	if empty == "" {
		empty = "没有匹配的命令"
	}
	return append(items, command.Item{ID: "no-match", Title: empty, Keywords: query, Disabled: true})
}

func paletteMatches(items []command.Item, query string) bool {
	terms := strings.Fields(query)
	for _, item := range items {
		matched := true
		for _, term := range terms {
			if !paletteTextMatches(item.Title, term) && !paletteTextMatches(item.Keywords, term) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func paletteTextMatches(text, query string) bool {
	q := []rune(query)
	if len(q) == 0 {
		return true
	}
	at := 0
	for _, r := range text {
		if paletteRuneEqual(r, q[at]) {
			at++
			if at == len(q) {
				return true
			}
		}
	}
	return false
}

func paletteRuneEqual(a, b rune) bool {
	if a == b {
		return true
	}
	for r := unicode.SimpleFold(a); r != a; r = unicode.SimpleFold(r) {
		if r == b {
			return true
		}
	}
	return false
}
