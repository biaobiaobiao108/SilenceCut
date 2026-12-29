package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func TestFilterRejectsSourceChangeDuringAnalysis(t *testing.T) {
	path := selectionExportFixture(t)
	wav, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wav = wav[:44+48000*2]
	binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-8))
	binary.LittleEndian.PutUint32(wav[40:44], uint32(len(wav)-44))
	item := asset{path: path}
	opts := filterOptions{preset: "中等"}
	replaced := false
	err = item.filter(t.Context(), opts, func(progress float64) {
		if progress >= .45 && !replaced {
			replaced = true
			if err := os.WriteFile(path, wav, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}, nil)
	if !replaced || err == nil || len(item.history.Clips) != 0 {
		t.Fatalf("source replaced = %t, filter error = %v, published cuts = %v", replaced, err, item.history.Clips)
	}
	if err := item.filter(t.Context(), opts, func(float64) {}, nil); err != nil {
		t.Fatal(err)
	}
	if item.info.Duration != timeline.Second || !validProjectClips(item.history.Clips, item.info.Duration) {
		t.Fatalf("retry returned duration %d and cuts %v", item.info.Duration, item.history.Clips)
	}
}

func TestSourceChangeStartsNewHistoryAndSavesOpenableProject(t *testing.T) {
	path := selectionExportFixture(t)
	item := &asset{path: path, name: filepath.Base(path)}
	opts := defaultFilterOptions()
	if err := item.filter(t.Context(), opts, func(float64) {}, nil); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	shortened := original[:44+48000*2]
	binary.LittleEndian.PutUint32(shortened[4:8], uint32(len(shortened)-8))
	binary.LittleEndian.PutUint32(shortened[40:44], uint32(len(shortened)-44))
	if err := os.WriteFile(path, shortened, 0600); err != nil {
		t.Fatal(err)
	}
	if err := item.filter(t.Context(), opts, func(float64) {}, nil); err != nil {
		t.Fatal(err)
	}
	if item.info.Duration != timeline.Second || item.history.CanUndo() {
		t.Fatalf("source replacement kept old history: duration=%d undo=%t", item.info.Duration, item.history.CanUndo())
	}
	item.history.Undo()
	state := &app{
		assets: []*asset{item}, selected: item, opts: opts,
		projectState: projectState{savedOpts: opts},
	}
	project := filepath.Join(t.TempDir(), "换源.silencecut")
	if err := writeProject(project, state.snapshot(project)); err != nil {
		t.Fatal(err)
	}
	reopened, err := readProject(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.Assets) != 1 || reopened.Assets[0].Info.Duration != timeline.Second ||
		!validProjectClips(reopened.Assets[0].Clips, timeline.Second) {
		t.Fatalf("reopened source timeline is invalid: %+v", reopened.Assets)
	}
}

func TestProjectSourceRejectsChangeDuringWaveform(t *testing.T) {
	path := selectionExportFixture(t)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	shortened := original[:44+48000*2]
	binary.LittleEndian.PutUint32(shortened[4:8], uint32(len(shortened)-8))
	binary.LittleEndian.PutUint32(shortened[40:44], uint32(len(shortened)-44))
	replaced := false
	_, _, _, _, _, err = inspectProjectSource(t.Context(), path, stampOf(file), media.Info{}, false, false, func(progress float64) {
		if progress >= .45 && !replaced {
			replaced = true
			if writeErr := os.WriteFile(path, shortened, 0600); writeErr != nil {
				t.Fatal(writeErr)
			}
		}
	})
	if !replaced || err == nil {
		t.Fatalf("source replaced = %t, project load error = %v", replaced, err)
	}
}

func TestCloseWaitsForActiveJobBeforePrompting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	state := &app{projectState: projectState{projectDirty: true}, jobState: jobState{cancel: cancel}}
	if state.requestClose() || !state.closePending || ctx.Err() != context.Canceled {
		t.Fatal("closing a dirty project must wait for the canceled job")
	}
}

func TestCloseCancelsProjectSourceLoad(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	item := &asset{name: "pending.wav", pendingLoad: true}
	state := &app{selected: item, projectState: projectState{sourceJob: true, sourceCancel: cancel}}
	if !state.busy() {
		t.Fatal("a pending selected source did not block editing")
	}
	if !state.requestClose() {
		t.Fatal("a clean project did not close after canceling source loading")
	}
	if ctx.Err() != context.Canceled || state.sourceJob || state.sourceCancel != nil {
		t.Fatal("closing did not cancel project source loading")
	}
}

func TestProjectSourceOrderPrioritizesSelectedAsset(t *testing.T) {
	first, selected, last := &asset{name: "first"}, &asset{name: "selected"}, &asset{name: "last"}
	order := projectSourceOrder([]*asset{first, selected, last}, selected)
	if !slices.Equal(order, []*asset{selected, first, last}) {
		t.Fatalf("source order = %v", order)
	}
	state := &app{
		selected: selected,
		projectState: projectState{
			sourceJob: true,
		},
	}
	if state.busy() {
		t.Fatal("background source loading blocked the selected asset")
	}
	selected.pendingLoad = true
	if !state.busy() {
		t.Fatal("the selected asset did not block before its waveform was ready")
	}
}

func TestProjectSavingBlocksEditsAndClose(t *testing.T) {
	state := &app{projectState: projectState{projectSaving: true}}
	if !state.busy() || state.canSaveProject() || state.requestClose() {
		t.Fatal("saving must block editing, opening and closing", state.busy(), state.canSaveProject(), state.requestClose())
	}
}

func TestOpeningProjectClearsPreviewAndValidationState(t *testing.T) {
	state := &app{
		opts: defaultFilterOptions(), previewState: previewState{previewAudioOnly: true},
		jobState: jobState{validateSettings: true},
	}
	state.ensureUI()
	state.ui.settingsOpen.Set(true)
	state.loadProject(projectDocument{
		Version: projectVersion, Preset: "中等", Level: "-40", Before: "0.10", After: "0.10", Selected: -1,
	}, "", "", false)
	if state.previewAudioOnly || state.validateSettings {
		t.Fatalf("new project inherited transient state: audioOnly=%t validate=%t", state.previewAudioOnly, state.validateSettings)
	}
	if state.ui.settingsOpen.Peek() {
		t.Fatal("new project kept the previous settings popover open")
	}
}

func TestProjectLimits(t *testing.T) {
	t.Run("file size", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "large.silencecut")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxProjectFileSize + 1); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := readProject(path); !errors.Is(err, errProjectTooLarge) {
			t.Fatalf("readProject error = %v", err)
		}
	})

	t.Run("asset count", func(t *testing.T) {
		doc := projectDocument{Assets: make([]projectAsset, maxProjectAssets+1)}
		if err := validProjectLimits(doc); err == nil {
			t.Fatal("accepted too many assets")
		}
	})

	t.Run("path length", func(t *testing.T) {
		doc := projectDocument{Assets: []projectAsset{{Path: strings.Repeat("a", maxProjectPathBytes+1)}}}
		if err := validProjectLimits(doc); err == nil {
			t.Fatal("accepted an oversized asset path")
		}
	})

	t.Run("save", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "invalid.silencecut")
		doc := projectDocument{
			Version: projectVersion, Preset: "中等", Level: "-40", Before: "0.10", After: "0.10",
			Assets: make([]projectAsset, maxProjectAssets+1), Selected: 0,
		}
		if err := writeProject(path, doc); err == nil {
			t.Fatal("project limits were not enforced while saving")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid project was published: %v", err)
		}
	})
}

func TestAddRejectsAssetsBeyondProjectLimit(t *testing.T) {
	items, err := collectImports(t.Context(), make([]importSource, maxProjectAssets-1), []string{"first.wav", "second.wav"})
	if items != nil || err == nil || !strings.Contains(err.Error(), "项目最多包含") {
		t.Fatalf("limit: %v %v", items, err)
	}
}

func TestImportIdentity(t *testing.T) {
	dir := t.TempDir()
	first, alias, other := filepath.Join(dir, "first"), filepath.Join(dir, "alias"), filepath.Join(dir, "other")
	now := time.Now()
	for _, p := range []string{first, other} {
		if err := os.WriteFile(p, []byte{1}, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(first, alias); err != nil {
		t.Fatal(err)
	}
	items, err := collectImports(t.Context(), nil, []string{first, first, alias, other})
	if err != nil || len(items) != 2 || items[1].path != other {
		t.Fatalf("batch: %v %v", items, err)
	}
	existing := []importSource{{first, items[0].file}}
	items, err = collectImports(t.Context(), existing, []string{alias, other})
	if err != nil || len(items) != 1 || items[0].path != other {
		t.Fatalf("existing: %v %v", items, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := collectImports(ctx, existing, []string{other}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestPlaybackPositionDoesNotScheduleFullRecovery(t *testing.T) {
	item := &asset{info: media.Info{Duration: 30 * timeline.Second}}
	player := &testPreviewPlayer{playing: true}
	state := &app{
		selected: item,
		previewState: previewState{
			player: player,
		},
		projectState: projectState{
			projectDirty: true,
			recovery:     &recoveryFile{},
		},
	}
	for range 30 * 62 {
		player.at += 16 * time.Millisecond
		state.updatePlaybackPosition()
	}
	if !state.recoveryAt.IsZero() {
		t.Fatal("continuous playback scheduled a full recovery snapshot")
	}
	player.playing = false
	state.updatePlaybackPosition()
	if state.recoveryAt.IsZero() {
		t.Fatal("pausing did not schedule the explicit position snapshot")
	}
}

func TestSavedProjectClearsOnlyMatchingContentVersion(t *testing.T) {
	state := &app{projectState: projectState{
		projectPath: "old.silencecut", projectEpoch: 3, projectVersion: 5, projectDirty: true,
	}}
	if state.applySavedProject(2, 5, "other.silencecut", "other") {
		t.Fatal("a save from another project generation was applied")
	}
	if !state.applySavedProject(3, 4, "new.silencecut", "old-version") {
		t.Fatal("the current project generation was rejected")
	}
	if state.projectPath != "new.silencecut" || !state.projectDirty {
		t.Fatalf("stale content version cleared edits: path=%q dirty=%t", state.projectPath, state.projectDirty)
	}
	if !state.applySavedProject(3, 5, "new.silencecut", "latest") || state.projectDirty {
		t.Fatal("saving the captured content version did not clear dirty state")
	}
}

func TestProjectRoundTrip(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "源素材.wav")
	if err := os.WriteFile(source, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	baseline := []timeline.Clip{{Span: timeline.Span{End: 6_000_003}, Keep: true}}
	item := &asset{path: source, file: file, info: media.Info{Duration: baseline[0].End, Rate: 48000, Channels: 1},
		filtered: baseline, history: timeline.History{Clips: baseline}}
	a := &app{assets: []*asset{item}, selected: item,
		opts: filterOptions{preset: "自定义", level: "-38.5", before: "0.25", after: "0.33", ends: true},
		timelineState: timelineState{
			position: 2_000_009, viewLength: 3_000_011, viewStart: 1_000_005,
			selection: timeline.Span{Start: 1_000_006, End: 2_000_007},
		}}
	path := filepath.Join(dir, "项目.silencecut")
	if err := writeProject(path, a.snapshot(path)); err != nil {
		t.Fatal(err)
	}
	item.history.Edit(timeline.Span{Start: 1_015_027, End: 2_031_049}, false)
	if err := writeProject(path, a.snapshot(path)); err != nil {
		t.Fatal(err)
	}
	doc, err := readProject(path)
	if err != nil {
		t.Fatal(err)
	}
	saved := doc.Assets[0]
	if saved.Path != filepath.Base(source) || saved.Source != stampOf(file) || !slices.Equal(saved.Filtered, baseline) ||
		!slices.Equal(saved.Clips, item.history.Clips) || doc.Selected != 0 || doc.Position != a.position ||
		doc.ViewStart != a.viewStart || doc.ViewLength != a.viewLength || doc.Selection != a.selection ||
		!doc.Ends || doc.Level != a.opts.level {
		t.Fatalf("project round trip did not preserve the draft: %+v %+v", doc, saved)
	}
	doc.Assets[0].Clips[0].End--
	if err := writeProject(path, doc); err == nil {
		t.Fatal("saved a timeline with a gap")
	}
	if _, err := readProject(path); err != nil {
		t.Fatalf("rejected save replaced the valid project: %v", err)
	}
}

func TestProjectSaveRejectsInvalidAssetClips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid-clips.silencecut")
	doc := projectDocument{
		Version: projectVersion, Preset: "中等", Level: "-40", Before: "0.10", After: "0.10", Selected: 0,
		Assets: []projectAsset{{
			Path: "source.wav", Info: media.Info{Duration: timeline.Second, Rate: 48000, Channels: 1},
			Clips: []timeline.Clip{{Span: timeline.Span{End: 2 * timeline.Second}, Keep: true}},
		}},
	}
	if err := writeProject(path, doc); err == nil {
		t.Fatal("saved clips beyond the source duration")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid project was published: %v", err)
	}
}

func TestPresetChangeReusesCommittedPauseWindows(t *testing.T) {
	path := pauseWaveFixture(t, 36)
	item := &asset{path: path, name: filepath.Base(path)}
	medium := filterOptions{preset: "中等"}
	work := *item
	if err := work.filter(t.Context(), medium, func(float64) {}, nil); err != nil {
		t.Fatal(err)
	}
	item.commitFilter(&work)
	if len(item.pauseWindows) == 0 {
		t.Fatal("initial filter did not commit pause windows")
	}
	stamp := stampOf(item.file)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	clear(data[:44])
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, stamp.Modified, stamp.Modified); err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stampOf(file) != stamp {
		t.Skip("filesystem did not preserve the test source stamp")
	}
	previous := slices.Clone(item.history.Clips)
	work = *item
	if err := work.filter(t.Context(), filterOptions{preset: "慢"}, func(float64) {}, nil); err != nil {
		t.Fatalf("preset change decoded the source again: %v", err)
	}
	if slices.Equal(previous, work.history.Clips) {
		t.Fatal("preset change did not update the automatic cuts")
	}
	if !validProjectClips(work.history.Clips, work.info.Duration) {
		t.Fatalf("preset cuts are invalid: %+v", work.history.Clips)
	}
}

func pauseWaveFixture(t *testing.T, seconds int) string {
	t.Helper()
	const rate = 8000
	samples := rate * seconds
	wav := make([]byte, 44+samples*2)
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-8))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)
	binary.LittleEndian.PutUint16(wav[20:22], 1)
	binary.LittleEndian.PutUint16(wav[22:24], 1)
	binary.LittleEndian.PutUint32(wav[24:28], rate)
	binary.LittleEndian.PutUint32(wav[28:32], rate*2)
	binary.LittleEndian.PutUint16(wav[32:34], 2)
	binary.LittleEndian.PutUint16(wav[34:36], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:44], uint32(samples*2))
	for i := range samples {
		if (i/rate)%4 < 3 {
			value := int16(.2 * 32767 * math.Sin(float64(i)*2*math.Pi*180/rate))
			binary.LittleEndian.PutUint16(wav[44+i*2:], uint16(value))
		}
	}
	path := filepath.Join(t.TempDir(), "long-pauses.wav")
	if err := os.WriteFile(path, wav, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVersionOneProjectKeepsLegacyFirstAudioSelection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "旧项目.silencecut")
	clips := []timeline.Clip{{Span: timeline.Span{End: 2 * timeline.Second}, Keep: true}}
	doc := projectDocument{
		Version: 1, Preset: "中等", Level: "-40", Before: "0.10", After: "0.10",
		Assets: []projectAsset{{
			Path:     "旧素材.wav",
			Info:     media.Info{Duration: 2 * timeline.Second, Rate: 48000, Channels: 2},
			Filtered: clips, Clips: clips,
		}},
		Selected: 0,
	}
	if err := writeProject(path, doc); err != nil {
		t.Fatal(err)
	}
	loaded, err := readProject(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Version != projectVersion || !loaded.Assets[0].LegacyAudio {
		t.Fatalf("version one project was not migrated: %+v", loaded)
	}
	loaded.Assets[0].Info.AudioTrack = 1
	loaded.Assets[0].Info.AudioTrackID = 7
	loaded.Assets[0].Info.AudioDefault = true
	if err := writeProject(path, loaded); err != nil {
		t.Fatal(err)
	}
	reopened, err := readProject(path)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Assets[0].LegacyAudio || reopened.Assets[0].Info.AudioTrack != 1 ||
		reopened.Assets[0].Info.AudioTrackID != 7 {
		t.Fatalf("track identity was not persisted: %+v", reopened.Assets[0].Info)
	}
}

func TestInstalledAppSmokeFlow(t *testing.T) {
	source := selectionExportFixture(t)
	info, _, err := media.Waveform(t.Context(), source, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	clips := []timeline.Clip{
		{Span: timeline.Span{End: 800_000}, Keep: true},
		{Span: timeline.Span{Start: 800_000, End: 1_200_000}},
		{Span: timeline.Span{Start: 1_200_000, End: info.Duration}, Keep: true},
	}
	dir := t.TempDir()
	projectPath := filepath.Join(dir, "smoke.silencecut")
	doc := projectDocument{
		Version: projectVersion, Preset: "中等", Level: "-40", Before: "0.10", After: "0.10",
		Assets: []projectAsset{{
			Path: source, Info: info, Automatic: -40,
			Settings: timeline.Settings{Threshold: -40},
			Filtered: clips, Clips: clips,
		}},
		Selected: 0, ViewLength: info.Duration,
	}
	if err := writeProject(projectPath, doc); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "output")
	if err := runInstallSmoke(projectPath, output); err != nil {
		t.Fatal(err)
	}
	exported := filepath.Join(output, "选区素材.wav")
	rendered, _, err := media.Waveform(t.Context(), exported, func(float64) {})
	if err != nil || rendered.Duration < 1_580_000 || rendered.Duration > 1_620_000 {
		t.Fatalf("smoke export duration = %d, error %v", rendered.Duration, err)
	}
}

func TestProjectSaveRejectsStaleVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "项目.silencecut")
	first := &app{opts: filterOptions{preset: "慢"}}
	if err := first.saveProject(path, true); err != nil {
		t.Fatal(err)
	}
	stale := &app{}
	if err := stale.openProjectNow(path); err != nil {
		t.Fatal(err)
	}
	first.opts.preset = "快"
	first.markProject()
	if err := first.saveProject(path, false); err != nil {
		t.Fatal(err)
	}
	stale.opts.ends = true
	stale.markProject()
	if err := stale.saveProject(path, false); !errors.Is(err, errProjectConflict) || !stale.projectDirty {
		t.Fatalf("stale save = %v, dirty = %t", err, stale.projectDirty)
	}
	copyPath := filepath.Join(filepath.Dir(path), "副本.silencecut")
	if err := stale.saveProject(copyPath, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, preset string
		ends         bool
	}{{path, "快", false}, {copyPath, "慢", true}} {
		doc, err := readProject(tc.path)
		if err != nil || doc.Preset != tc.preset || doc.Ends != tc.ends {
			t.Fatalf("read %s: %+v, %v", tc.path, doc, err)
		}
	}
}

func TestProjectReadRevisionMatchesFileRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revision.silencecut")
	state := &app{opts: defaultFilterOptions()}
	if err := state.saveProject(path, true); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(strings.Repeat(" \n", 32<<10)); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	_, readRevision, err := readProjectVersion(path)
	if err != nil {
		t.Fatal(err)
	}
	fileRevision, err := projectRevision(path)
	if err != nil || readRevision != fileRevision {
		t.Fatalf("project revision mismatch: read=%q file=%q error=%v", readRevision, fileRevision, err)
	}
}

func TestProjectSaveAsRequiresConfirmedOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "已有项目.silencecut")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	source := &app{opts: filterOptions{preset: "慢"}}
	if err := source.saveProjectAs(path, ""); err == nil {
		t.Fatal("save as replaced an existing target without confirmation")
	}
	original, err := os.ReadFile(path)
	if err != nil || string(original) != "old" {
		t.Fatalf("unconfirmed target changed: %q, %v", original, err)
	}
	revision, err := projectRevision(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.saveProjectAs(path, revision); err != nil {
		t.Fatal(err)
	}
	doc, err := readProject(path)
	if err != nil || doc.Preset != "慢" || source.projectPath != path || source.projectDirty {
		t.Fatalf("save as over existing target: %+v, %v, path=%s dirty=%t", doc, err, source.projectPath, source.projectDirty)
	}

	revision, err = projectRevision(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("changed elsewhere"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.saveProjectAs(path, revision); !errors.Is(err, errProjectConflict) {
		t.Fatalf("save as overwrote a target changed after confirmation: %v", err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "changed elsewhere" {
		t.Fatalf("changed target was overwritten: %q, %v", current, err)
	}

	revision, err = projectRevision(path)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockProjectSave(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := source.saveProjectAs(path, revision); !errors.Is(err, errProjectConflict) {
		t.Fatalf("save as while target is locked: %v", err)
	}
}

func TestProjectSavePathAddsExtensionBeforeCheckingTarget(t *testing.T) {
	if got := projectSavePath(filepath.Join("tmp", "example")); got != filepath.Join("tmp", "example.silencecut") {
		t.Fatalf("save path = %q", got)
	}
	if got := projectSavePath(filepath.Join("tmp", "example.SILENCECUT")); got != filepath.Join("tmp", "example.SILENCECUT") {
		t.Fatalf("existing extension changed: %q", got)
	}
}

func TestProjectRejectsInvalidOptions(t *testing.T) {
	duration := 5 * timeline.Second
	clips := []timeline.Clip{{Span: timeline.Span{End: duration}, Keep: true}}
	item := &asset{
		path: "source.wav", name: "source.wav", info: media.Info{Duration: duration, Rate: 48000, Channels: 1},
		history: timeline.History{Clips: clips}, filtered: clips,
	}
	base := (&app{
		assets: []*asset{item}, selected: item,
		opts: filterOptions{preset: "自定义", level: "-40", before: "0.1", after: "0.2"},
		timelineState: timelineState{
			position: timeline.Second, viewLength: 2 * timeline.Second,
			selection: timeline.Span{Start: timeline.Second, End: 2 * timeline.Second},
		},
	}).snapshot("")
	tests := []struct {
		name string
		edit func(*projectDocument)
	}{
		{"unknown preset", func(doc *projectDocument) { doc.Preset = "未知" }},
		{"selected out of range", func(doc *projectDocument) { doc.Selected = 2 }},
		{"view outside media", func(doc *projectDocument) { doc.ViewStart = duration }},
		{"selection outside media", func(doc *projectDocument) { doc.Selection.End = duration + 1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := base
			doc.Assets = slices.Clone(base.Assets)
			tt.edit(&doc)
			path := filepath.Join(t.TempDir(), "invalid.silencecut")
			if err := writeProject(path, base); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeProject(path, doc); err == nil {
				t.Fatal("invalid project was written")
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(before, after) {
				t.Fatal("invalid save replaced the existing project")
			}
		})
	}
}

func TestInvalidDraftKeepsLastValidProjectOptions(t *testing.T) {
	duration := 5 * timeline.Second
	clips := []timeline.Clip{{Span: timeline.Span{End: duration}, Keep: true}}
	item := &asset{
		path: "source.wav", name: "source.wav", info: media.Info{Duration: duration, Rate: 48000, Channels: 1},
		history: timeline.History{Clips: clips}, filtered: clips,
	}
	valid := filterOptions{preset: "自定义", level: "-38", before: "0.2", after: "0.3", ends: true}
	a := &app{
		assets: []*asset{item}, selected: item, opts: valid,
		projectState: projectState{savedOpts: valid},
	}
	a.opts.before = ""
	a.markProject()
	path := filepath.Join(t.TempDir(), "draft.silencecut")
	if err := writeProject(path, a.snapshot(path)); err != nil {
		t.Fatal(err)
	}
	doc, err := readProject(path)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Before != valid.before || doc.Level != valid.level || doc.After != valid.after ||
		!slices.Equal(doc.Assets[0].Clips, clips) {
		t.Fatalf("saved invalid draft or lost clips: %+v", doc)
	}
}

func TestReadRepairsInvalidLegacyFilterDraft(t *testing.T) {
	duration := 5 * timeline.Second
	clips := []timeline.Clip{{Span: timeline.Span{End: duration}, Keep: true}}
	item := &asset{
		path: "source.wav", name: "source.wav", info: media.Info{Duration: duration, Rate: 48000, Channels: 1},
		history: timeline.History{Clips: clips}, filtered: clips,
	}
	valid := filterOptions{preset: "自定义", level: "-40", before: "0.1", after: "0.2"}
	a := &app{assets: []*asset{item}, selected: item, opts: valid}
	doc := a.snapshot("")
	doc.Before = ""
	doc.After = "NaN"
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legacy.silencecut")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	repaired, err := readProject(path)
	if err != nil {
		t.Fatal(err)
	}
	if !repaired.optionsRepaired || repaired.Preset != "自定义" ||
		repaired.Before != defaultFilterOptions().before || repaired.After != defaultFilterOptions().after ||
		!slices.Equal(repaired.Assets[0].Clips, clips) {
		t.Fatalf("legacy draft was not repaired safely: %+v", repaired)
	}
}

func TestProjectConcurrentSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "项目.silencecut")
	first, second := &app{opts: filterOptions{preset: "中等"}}, &app{opts: filterOptions{preset: "中等"}}
	if err := first.saveProject(path, true); err != nil {
		t.Fatal(err)
	}
	if err := second.openProjectNow(path); err != nil {
		t.Fatal(err)
	}
	first.opts.preset, second.opts.preset = "慢", "快"
	first.markProject()
	second.markProject()
	start := make(chan struct{})
	var workers sync.WaitGroup
	results := make(chan error, 2)
	for _, editor := range []*app{first, second} {
		workers.Go(func() {
			<-start
			results <- editor.saveProject(path, false)
		})
	}
	close(start)
	workers.Wait()
	close(results)
	saved, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			saved++
		case errors.Is(err, errProjectConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if saved != 1 || conflicts != 1 {
		t.Fatalf("concurrent saves: %d committed, %d conflicts", saved, conflicts)
	}
}

func TestSameDirectoryProjectsCanSaveIndependently(t *testing.T) {
	dir := t.TempDir()
	firstPath, secondPath := filepath.Join(dir, "first.silencecut"), filepath.Join(dir, "second.silencecut")
	first, second := &app{opts: filterOptions{preset: "中等"}}, &app{opts: filterOptions{preset: "中等"}}
	if err := first.saveProject(firstPath, true); err != nil {
		t.Fatal(err)
	}
	if err := second.saveProject(secondPath, true); err != nil {
		t.Fatal(err)
	}
	lock, err := lockProjectSave(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if err := first.saveProject(firstPath, false); !errors.Is(err, errProjectConflict) {
		t.Fatalf("save while the same project is locked: %v", err)
	}
	if err := second.saveProject(secondPath, false); err != nil {
		t.Fatalf("save while a different project is locked: %v", err)
	}
}

func TestRecoverySkipsActiveSessions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config[work]")
	first, previous, err := openRecoveryAt(dir)
	if err != nil || len(previous) != 0 {
		t.Fatalf("first launch: %v, %v", previous, err)
	}
	t.Cleanup(func() { first.close(false) })
	state := &app{
		projectState: projectState{recovery: first, projectDirty: true, projectPath: "existing.silencecut"},
		opts:         filterOptions{preset: "中等"},
	}
	if err := state.writeRecovery(); err != nil {
		t.Fatal(err)
	}
	second, previous, err := openRecoveryAt(dir)
	if err != nil || len(previous) != 0 {
		t.Fatalf("active snapshot must stay private to the owner: %v, %v", previous, err)
	}
	second.close(true)
	first.close(false)
	third, previous, err := openRecoveryAt(dir)
	if err != nil || len(previous) != 1 {
		t.Fatalf("stale snapshot should be available: %v, %v", previous, err)
	}
	defer third.close(true)
	defer closeRecoveries(previous, true)
	doc, err := readProject(previous[0].snapshotPath())
	if err != nil || doc.Project != state.projectPath {
		t.Fatalf("stale snapshot was not readable: %+v, %v", doc, err)
	}
}

func TestInstanceLock(t *testing.T) {
	dir := t.TempDir()
	first, err := lockInstanceAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := lockInstanceAt(dir); !errors.Is(err, errInstanceRunning) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("expected the second launch to be rejected, got %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := lockInstanceAt(dir)
	if err != nil {
		t.Fatalf("could not launch after the first instance closed: %v", err)
	}
	defer next.Close()
}

func TestRecoveryFindsSnapshotWithoutLockFile(t *testing.T) {
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "session-legacy"+projectExt)
	state := &app{opts: defaultFilterOptions()}
	if err := writeProject(snapshot, state.recoverySnapshot()); err != nil {
		t.Fatal(err)
	}
	current, previous, err := openRecoveryAt(dir)
	defer current.close(true)
	defer closeRecoveries(previous, true)
	if err != nil || len(previous) != 1 || previous[0].snapshotPath() != snapshot {
		t.Fatalf("expected the legacy snapshot to be recovered, got %v, %v", previous, err)
	}
	if _, err := readProject(snapshot); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryKeepsIndependentSessions(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	create := func(name string, modified time.Time) (string, string) {
		t.Helper()
		raw := filepath.Join(dir, name)
		snapshot := raw + projectExt
		if err := os.WriteFile(raw, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(snapshot, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{raw, snapshot} {
			if err := os.Chtimes(path, modified, modified); err != nil {
				t.Fatal(err)
			}
		}
		return raw, snapshot
	}
	oldRaw, oldSnapshot := create("session-old", now.Add(-2*time.Hour))
	newRaw, newSnapshot := create("session-new", now.Add(-time.Hour))
	orphan := filepath.Join(dir, "session-orphan")
	if err := os.WriteFile(orphan, nil, 0600); err != nil {
		t.Fatal(err)
	}

	current, previous, err := openRecoveryAt(dir)
	if err != nil || len(previous) != 2 || previous[0].file.Name() != newRaw || previous[1].file.Name() != oldRaw {
		t.Fatalf("stale sessions were not all retained: %v, %v", previous, err)
	}
	t.Cleanup(func() {
		current.close(true)
		closeRecoveries(previous, true)
	})
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan recovery remains at %s: %v", orphan, err)
	}
	for _, path := range []string{oldRaw, oldSnapshot, newRaw, newSnapshot} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("independent recovery was removed at %s: %v", path, err)
		}
	}
}

func TestCorruptRecoveryIsPreserved(t *testing.T) {
	dir := t.TempDir()
	first, _, err := openRecoveryAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.close(true) })
	state := &app{projectState: projectState{recovery: first, projectDirty: true}, opts: filterOptions{preset: "中等"}}
	if err := state.writeRecovery(); err != nil {
		t.Fatal(err)
	}
	snapshot := first.file.Name() + projectExt
	raw := first.file.Name()
	first.close(false)
	if err := os.WriteFile(snapshot, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}

	current, previous, err := openRecoveryAt(dir)
	if err != nil || len(previous) != 1 {
		t.Fatalf("open corrupt recovery: %v, %v", current, previous)
	}
	t.Cleanup(func() { current.close(true) })
	state.offerRecoveries(previous)
	if !strings.Contains(state.status, "恢复快照已损坏并保留") {
		t.Fatalf("status = %q", state.status)
	}
	for _, path := range []string{snapshot, raw} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("corrupt recovery was removed at %s: %v", path, err)
		}
	}
}

func TestRecoveryRemovesOrphanLocks(t *testing.T) {
	dir := t.TempDir()
	orphan := filepath.Join(dir, "session-orphan")
	if err := os.WriteFile(orphan, nil, 0600); err != nil {
		t.Fatal(err)
	}
	current, previous, err := openRecoveryAt(dir)
	if err != nil || len(previous) != 0 {
		t.Fatalf("open with orphan: %v, %v", current, previous)
	}
	current.close(true)
	for _, path := range []string{orphan} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("orphan recovery remains at %s: %v", path, err)
		}
	}
}

func TestAsyncRecoveryRespectsClearAndClose(t *testing.T) {
	dir := t.TempDir()
	rec, _, err := openRecoveryAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.close(true) })

	clips := []timeline.Clip{{Span: timeline.Span{End: 2 * timeline.Second}, Keep: true}}
	item := &asset{
		path: "sample.wav", name: "sample.wav",
		info:     media.Info{Duration: 2 * timeline.Second, Rate: 48000, Channels: 1},
		filtered: slices.Clone(clips),
		history:  timeline.History{Clips: clips},
	}
	state := &app{
		assets: []*asset{item}, selected: item, opts: filterOptions{preset: "中等"},
		projectState: projectState{recovery: rec, projectDirty: true},
	}

	// Snapshot must isolate its slices from subsequent UI edits.
	doc := state.recoverySnapshot()
	item.history.Clips[0].Keep = false
	if !doc.Assets[0].Clips[0].Keep {
		t.Fatal("recovery snapshot shares slice storage with live timeline")
	}

	// Stale generation must not resurrect a cleared snapshot.
	staleGen := rec.gen.Load()
	state.clearRecovery()
	target := rec.file.Name() + projectExt
	if err := rec.writeSnapshot(target, doc, staleGen); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale recovery snapshot resurrected: %v", err)
	}

	// Async recovery writes in background and completes before workers.Wait returns.
	state.startAsyncRecovery()
	state.workers.Wait()
	if _, err := readProject(target); err != nil {
		t.Fatalf("async recovery snapshot unreadable: %v", err)
	}
}
