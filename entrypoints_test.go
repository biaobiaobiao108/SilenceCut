package main

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func TestExternalProjectOpen(t *testing.T) {
	a := &app{opts: defaultFilterOptions()}
	dir := t.TempDir()
	filename := "新 项目.SILENCECUT"
	path := filepath.Join(dir, filename)
	if err := writeProject(path, a.snapshot("")); err != nil {
		t.Fatal(err)
	}
	args := []string{filename}
	paths := launchPaths(args, dir)
	if paths[0] != path || args[0] != filename {
		t.Fatalf("paths = %v, original arguments = %v", paths, args)
	}
	a.openLaunchPaths(append(paths, "素材.wav"))
	if a.projectPath != "" || a.status != "请一次打开一个项目" {
		t.Fatalf("mixed launch opened a project: %q, %q", a.projectPath, a.status)
	}
	a.picking = true
	a.openLaunchPaths(paths)
	if a.projectPath != "" || a.pendingProject != path {
		t.Fatalf("busy launch was not retained: %q, %q", a.projectPath, a.pendingProject)
	}
	view := ui.NewTester(a.view, 930, 690)
	if !view.HasText("打开该项目") || a.projectPath != "" {
		t.Fatal("busy request or its pending action was missing")
	}
	secondPath := filepath.Join(dir, "后一个项目.silencecut")
	if err := writeProject(secondPath, a.snapshot("")); err != nil {
		t.Fatal(err)
	}
	a.openLaunchPaths([]string{secondPath})
	a.openLaunchPaths([]string{"待导入.wav"})
	a.picking = false
	if a.pendingProject != secondPath || !slices.Equal(a.pendingAssets, []string{"待导入.wav"}) {
		t.Fatalf("launch requests were not handled separately: project=%q assets=%v", a.pendingProject, a.pendingAssets)
	}
	a.touch()
	view.Frame()
	if !view.HasText("打开该项目") || !view.HasText("导入已保留素材") {
		t.Fatal("retained project and asset actions were not exposed")
	}
	a.pendingProject = ""
	a.pendingAssets = nil
	if err := a.openProjectNow(path); err != nil || a.projectPath != path {
		t.Fatalf("retained project could not open: %q, %v", a.projectPath, err)
	}
	a.projectDirty = true
	a.openLaunchPaths(paths)
	if !a.projectDirty || a.picking {
		t.Fatal("opening the same project disturbed unsaved edits")
	}
}

func TestCommandPalette(t *testing.T) {
	item := &asset{name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second}}
	a := &app{opts: defaultFilterOptions(), assets: []*asset{item}, selected: item}
	view := ui.NewTester(a.view, 930, 690)
	if err := view.Click("口播.wav"); err != nil || !view.Focused("口播.wav") {
		t.Fatalf("cannot focus the opener: %v", err)
	}
	view.Key(commandPaletteModifier(), ui.KeySlash)
	if !a.commands.Open.Peek() || !view.Focused("命令面板") {
		t.Fatal("shortcut did not focus the command search")
	}
	if dialog, ok := view.AccessByRole(ui.RoleDialog, "命令面板"); !ok || dialog.Bounds.X < 0 || dialog.Bounds.Y < 0 ||
		dialog.Bounds.W <= 0 || dialog.Bounds.H <= 0 || dialog.Bounds.X+dialog.Bounds.W > 930 || dialog.Bounds.Y+dialog.Bounds.H > 690 {
		t.Fatalf("command palette exceeds the minimum window: %+v", dialog.Bounds)
	}
	if match, ok := view.AccessByRole(ui.RoleListItem, "播放"); !ok || !match.Disabled {
		t.Fatal("unavailable playback was not listed as disabled")
	}
	view.Key(0, ui.KeyEscape)
	if a.commands.Open.Peek() || !view.Focused("口播.wav") {
		t.Fatal("Escape did not restore opener focus")
	}
	view.Key(commandPaletteModifier(), ui.KeySlash)
	view.Compose("yuanshi", 7)
	view.Type("原始")
	if _, ok := view.AccessByRole(ui.RoleListItem, "切换到原始试听"); !ok {
		t.Fatal("committed Chinese search did not find preview mode")
	}
	titles := map[string]bool{}
	for _, action := range a.paletteActions() {
		titles[action.item.ID] = true
	}
	for _, id := range []string{"invert", "sample"} {
		if !titles[id] {
			t.Fatalf("command %q is not discoverable", id)
		}
	}
	view.Key(0, ui.KeyEnter)
	view.Frame()
	view.Frame()
	if a.commands.Open.Peek() || !a.originalPreview || !view.Focused("口播.wav") {
		t.Fatal("selection did not close, run once, and restore focus")
	}
}

func TestCommandPaletteKeepsSizeWhileSearching(t *testing.T) {
	item := &asset{name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second}}
	a := &app{opts: defaultFilterOptions(), assets: []*asset{item}, selected: item}
	view := ui.NewTester(a.view, 930, 690)
	view.Key(commandPaletteModifier(), ui.KeySlash)

	dialog := func() ui.Rect {
		t.Helper()
		node, ok := view.AccessByRole(ui.RoleDialog, "命令面板")
		if !ok || node.Offscreen {
			t.Fatal("missing command palette dialog")
		}
		return node.Bounds
	}
	initial := dialog()
	capture := func(name string) {
		if folder := os.Getenv("SILENCECUT_TEST_CAPTURE"); folder != "" {
			saveView(t, view, filepath.Join(folder, name))
		}
	}
	capture("command-palette-initial.png")
	// Dialog height derives from font metrics, which differ by subpixel
	// amounts across runners between placeholder and typed text. A real
	// size change (e.g. the no-results row growing the dialog) is a full
	// text line, far above this tolerance.
	sameSize := func(got ui.Rect) bool {
		return math.Abs(float64(got.W-initial.W)) <= .1 && math.Abs(float64(got.H-initial.H)) <= .1
	}
	view.Type("导出")
	if got := dialog(); !sameSize(got) {
		t.Fatalf("search changed command palette size: before %+v, after %+v", initial, got)
	}
	capture("command-palette-match.png")
	if _, ok := view.AccessByRole(ui.RoleListItem, "没有匹配的命令"); ok {
		t.Fatal("no-results row appeared while commands matched")
	}
	view.Type("zzzz")
	if got := dialog(); !sameSize(got) {
		t.Fatalf("empty search changed command palette size: before %+v, after %+v", initial, got)
	}
	capture("command-palette-empty.png")
	empty, ok := view.AccessByRole(ui.RoleListItem, "没有匹配的命令")
	if !ok || !empty.Disabled || empty.Offscreen {
		t.Fatalf("missing disabled no-results row: %+v", empty)
	}
}

func TestCommandPaletteMatcherMatchesMyGoRows(t *testing.T) {
	item := &asset{name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second}}
	a := &app{opts: defaultFilterOptions(), assets: []*asset{item}, selected: item}
	view := ui.NewTester(a.view, 930, 690)
	view.Key(commandPaletteModifier(), ui.KeySlash)
	for _, tc := range []struct {
		query string
		match bool
	}{
		{"", true},
		{"   ", true},
		{"project", true},
		{"导出", true},
		{"当前 素材", true},
		{"原始 试听", true},
		{"zzzz", false},
	} {
		a.commands.Query.Set(tc.query)
		view.Frame()
		rows, noMatch := 0, false
		for _, node := range view.AccessAll() {
			if node.Role != ui.RoleListItem || node.Offscreen {
				continue
			}
			if node.Name == "没有匹配的命令" {
				noMatch = true
				continue
			}
			rows++
		}
		if (rows > 0) != tc.match || noMatch == tc.match {
			t.Fatalf("query %q: MyGo rows=%d, no-match=%t, expected match=%t", tc.query, rows, noMatch, tc.match)
		}
	}
}

func TestTransientStatusExpiresWithoutClearingNewErrors(t *testing.T) {
	a := &app{}
	a.notice("已保存项目 · 示例.silencecut")
	view := ui.NewTester(a.view, 930, 690)
	if !view.HasText("已保存项目 · 示例.silencecut") {
		t.Fatal("transient status was not shown")
	}
	a.noticeUntil = time.Now().Add(-time.Second)
	view.Advance(5 * time.Second)
	if a.status != "" || view.HasText("已保存项目 · 示例.silencecut") {
		t.Fatal("transient status did not collapse")
	}
	a.notice("已复制素材路径")
	a.status = "无法保存项目 · 磁盘已满"
	a.noticeUntil = time.Now().Add(-time.Second)
	view.Advance(5 * time.Second)
	if a.status != "无法保存项目 · 磁盘已满" {
		t.Fatal("a new error was cleared by an older transient notice")
	}
}

func TestCommandPaletteScrollsByWholeRows(t *testing.T) {
	item := &asset{name: "口播.wav", info: media.Info{Duration: 5 * timeline.Second}}
	a := &app{opts: defaultFilterOptions(), assets: []*asset{item}, selected: item}
	view := ui.NewTester(a.view, 930, 690)
	view.Key(commandPaletteModifier(), ui.KeySlash)

	bounds := func(role ui.AccessRole) ui.Rect {
		t.Helper()
		node, ok := view.AccessByRole(role, "命令面板")
		if !ok || node.Offscreen {
			t.Fatalf("missing command palette element with role %v", role)
		}
		return node.Bounds
	}
	dialog, field, list := bounds(ui.RoleDialog), bounds(ui.RoleComboBox), bounds(ui.RoleList)
	first, ok := view.AccessByRole(ui.RoleListItem, "打开项目")
	if !ok || first.Bounds.H == 0 {
		t.Fatal("missing the first command row")
	}
	assertRows := func(firstPosition, selectedPosition int) {
		t.Helper()
		if bounds(ui.RoleDialog) != dialog || bounds(ui.RoleComboBox) != field || bounds(ui.RoleList) != list {
			t.Fatal("command palette moved during keyboard navigation")
		}
		rows, selected := 0, 0
		for _, node := range view.AccessAll() {
			if node.Role != ui.RoleListItem || node.Offscreen {
				continue
			}
			y := list.Y + float32(rows)*first.Bounds.H
			if node.Bounds.Y != y || node.Bounds.H != first.Bounds.H || node.PosInSet != firstPosition+rows {
				t.Fatalf("command %q (position %d) is clipped or misaligned: %+v", node.Name, node.PosInSet, node.Bounds)
			}
			if node.Selected {
				selected = node.PosInSet
			}
			rows++
		}
		if rows != 6 || selected != selectedPosition || list.H != float32(rows)*first.Bounds.H {
			t.Fatalf("visible rows = %d, selected position = %d, viewport = %+v", rows, selected, list)
		}
	}
	assertRows(1, 1)
	for _, selected := range []int{2, 3, 4, 7, 10} {
		view.Key(0, ui.KeyDown)
		assertRows(max(1, selected-5), selected)
	}
	for range 5 {
		view.Key(0, ui.KeyUp)
	}
	assertRows(1, 1)
}

func TestPreviewThumbControls(t *testing.T) {
	p := &testPreviewPlayer{at: 2 * time.Second}
	item := &asset{info: media.Info{Video: true, Duration: 5 * timeline.Second}}
	a := &app{selected: item, previewState: previewState{player: p}, timelineState: timelineState{position: 2 * timeline.Second, viewStart: timeline.Second}}
	if state := a.previewThumbState(); state.playEnabled || !state.stopEnabled {
		t.Fatalf("filtered preview with no retained segment: %+v", state)
	}
	a.originalPreview = true
	a.togglePlay()
	if state := a.previewThumbState(); !state.playing || !state.playEnabled || !state.stopEnabled {
		t.Fatalf("original preview during playback: %+v", state)
	}
	a.stopPreviewAndRewind()
	if state := a.previewThumbState(); state.playing || p.at != 0 || a.position != 0 || a.viewStart != 0 {
		t.Fatalf("stop did not pause and rewind: %+v, actual position = %v", state, p.at)
	}
	a.picking = true
	if state := a.previewThumbState(); state.playEnabled || state.stopEnabled {
		t.Fatalf("busy preview controls: %+v", state)
	}
}
