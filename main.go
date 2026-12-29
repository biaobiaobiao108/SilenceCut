package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

const title = "极速过滤"

var fileTypes = []string{"mp4", "mov", "m4v", "mkv", "webm", "avi", "mpg", "mpeg", "ts", "m2ts", "flv", "wmv", "wav", "mp3", "m4a", "aac", "flac", "ogg", "opus", "aif", "aiff", "caf", "wma", "ac3"}
var presets = []string{"慢", "中等", "快", "自定义"}

type filterOptions struct {
	preset, level, before, after string
	ends                         bool
}

func defaultFilterOptions() filterOptions {
	return filterOptions{preset: "中等", level: "-40", before: "0.10", after: "0.10"}
}

func (f filterOptions) settings(automatic float64) (timeline.Settings, error) {
	s := timeline.Settings{Threshold: automatic, OnlyEnds: f.ends}
	switch f.preset {
	case "慢":
		s.MinPause, s.Before, s.After, s.BreathMargin = 280_000, 100_000, 120_000, 10
	case "中等":
		s.MinPause, s.Before, s.After, s.BreathMargin = 200_000, 65_000, 80_000, 7
	case "快":
		s.MinPause, s.Before, s.After, s.BreathMargin = 140_000, 35_000, 50_000, 4
	case "自定义":
		values, issues := f.custom()
		for _, issue := range issues {
			if issue != "" {
				return s, errors.New(issue)
			}
		}
		s.Threshold = values[0]
		s.Before, s.After = int64(math.Round(values[1]*1e6)), int64(math.Round(values[2]*1e6))
	}
	return s, nil
}

func (f filterOptions) custom() (values [3]float64, issues [3]string) {
	for i, field := range [...]struct {
		text, issue string
		min, max    float64
	}{
		{f.level, "请输入 −70 到 20 dB", -70, 20},
		{f.before, "请输入 0 到 10 秒", 0, 10},
		{f.after, "请输入 0 到 10 秒", 0, 10},
	} {
		value, err := strconv.ParseFloat(strings.TrimSpace(field.text), 64)
		if err != nil || math.IsNaN(value) || value < field.min || value > field.max {
			issues[i] = field.issue
		}
		values[i] = value
	}
	return
}

type asset struct {
	path, name    string
	file          os.FileInfo
	info          media.Info
	peaks         []timeline.Peak
	pauseWindows  []media.PauseWindow
	waveform      timeline.Waveform
	pendingWave   *analysisWave
	waveRevision  uint64
	waveCache     waveformCache
	overviewCache waveformCache
	keptRevision  uint64
	keptLength    int64
	keptValid     bool
	automatic     float64
	settings      timeline.Settings
	history       timeline.History
	filtered      []timeline.Clip
	analyzing     bool
	issue         string
	exportIssue   string
	source        sourceStamp
	offline       bool
	pendingLoad   bool
	legacyAudio   bool
}

type analysisWave struct {
	info media.Info
	wave timeline.Waveform
}

type player interface {
	Play()
	Pause()
	Playing() bool
	Position() time.Duration
	Seek(time.Duration)
	Close()
}

type jobState struct {
	cancel                      context.CancelFunc
	job, status, outputDir      string
	publishedDir                string
	progress                    float64
	picking, closing, canceling bool
	validateSettings            bool
	noticeUntil                 time.Time
	noticeText                  string
	pendingProject              string
	pendingAssets               []string
	refilter                    []*asset
	refilterCount               int
}

type app struct {
	win      *mygo.Window
	workers  sync.WaitGroup
	assets   []*asset
	selected *asset
	opts     filterOptions
	jobState
	previewState
	timelineState
	projectState
	analysisCache *analysisCache
	commands      command.State
	thumbBar      previewThumbBar
	ui            uiSignals
}

func main() {
	if len(os.Args) == 4 && os.Args[1] == "--install-smoke" {
		if err := runInstallSmoke(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	mygo.App.SetName("SilenceCut")
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	config, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	config = filepath.Join(config, "SilenceCut")
	instance, err := lockInstanceAt(config)
	if errors.Is(err, errInstanceRunning) {
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	defer instance.Close()

	cacheRoot, err := os.UserCacheDir()
	if err != nil {
		log.Fatal(err)
	}
	analysisCache := newAnalysisCache(filepath.Join(cacheRoot, "SilenceCut", "WaveformCache"))
	if err := analysisCache.prune(); err != nil {
		log.Printf("无法清理波形缓存: %v", err)
	}
	opts := defaultFilterOptions()
	state := &app{
		opts: opts, projectState: projectState{savedOpts: opts},
		analysisCache: analysisCache,
	}
	recovery, previous, recoveryErr := openRecoveryAt(filepath.Join(config, "Recovery"))
	state.recovery = recovery
	if recoveryErr != nil {
		state.status = "无法启动项目恢复 · " + recoveryErr.Error()
	}
	defer state.recovery.close(false)
	startupPaths := slices.Clone(os.Args[1:])
	var earlyLaunches [][]string
	startupReady := false
	// Finder opens separate documents; command-line batches stay whole so mixed paths are rejected.
	mygo.App.OnOpenFile(func(path string) {
		if !isProject(path) {
			return
		}
		if !startupReady {
			if !slices.Contains(startupPaths, path) {
				startupPaths = append(startupPaths, path)
			}
			return
		}
		state.receiveLaunch([]string{path})
	})
	mygo.App.OnSecondInstance(func(args []string, workingDir string) {
		paths := launchPaths(args, workingDir)
		if !startupReady {
			if len(startupPaths) == 0 {
				startupPaths = paths
			} else if len(paths) > 0 {
				earlyLaunches = append(earlyLaunches, paths)
			}
			return
		}
		state.receiveLaunch(paths)
	})
	mygo.App.WhenReady(func() {
		mygo.Theme.SetSource(mygo.ThemeDark)
		state.win = mygo.NewWindow(mygo.WindowOptions{
			Title: title, Width: 1180, Height: 790, MinWidth: 930, MinHeight: 690,
			TitleBarStyle:        mygo.TitleBarHidden,
			TitleBarHeight:       topBarHeight,
			TrafficLightPosition: &mygo.Point{X: 18, Y: 16},
			Vibrancy:             mygo.VibrancySidebar,
			BackgroundColor:      windowBackground,
			Content:              ui.View(state.view),
		})
		state.win.SetWindowButtonsTheme(mygo.ThemeDark)
		if runtime.GOOS == "windows" {
			var icon bytes.Buffer
			if err := png.Encode(&icon, appIcon.Image(128, 128, nil)); err != nil {
				log.Print(err)
			} else if err := state.win.SetIcon(icon.Bytes()); err != nil {
				log.Print(err)
			}
			state.win.OnMinimize(state.minimizePreview)
			state.win.OnRestore(state.restorePreview)
		}
		state.win.OnClose(func(e *mygo.CloseEvent) {
			if !state.requestClose() {
				e.PreventDefault()
			}
		})
		state.win.OnClosed(func() {
			state.closing = true
			state.cancelProjectSources()
			state.stopBackgroundPreview()
			if state.closeApproved || !state.projectDirty {
				state.clearRecovery()
			} else if err := state.writeRecovery(); err != nil {
				log.Print(err)
			}
			state.closePreview()
			if state.cancel != nil {
				state.cancel()
			}
		})
		state.win.OnReadyToShow(func() {
			state.win.Update(func() {
				if state.closing {
					return
				}
				startupReady = true
				switch {
				case len(startupPaths) > 0:
					state.openLaunchPaths(startupPaths)
				case len(previous) > 0:
					state.offerRecoveries(previous)
				}
				for _, paths := range earlyLaunches {
					state.receiveLaunch(paths)
				}
				startupPaths = nil
				earlyLaunches = nil
			})
		})
	})
	err = mygo.App.Run()
	for _, item := range previous {
		item.close(false)
	}
	state.workers.Wait()
	if err != nil {
		log.Fatal(err)
	}
}

func launchPaths(args []string, workingDir string) []string {
	paths := slices.Clone(args)
	for i, path := range paths {
		if path != "" && !filepath.IsAbs(path) {
			paths[i] = filepath.Join(workingDir, path)
		}
	}
	return paths
}

func (a *app) receiveLaunch(paths []string) {
	if a.win == nil || a.closing {
		return
	}
	if a.win.IsMinimized() {
		a.win.Restore()
	}
	a.win.Show()
	a.win.Focus()
	a.openLaunchPaths(paths)
	a.touch()
}

func (a *app) openLaunchPaths(paths []string) {
	if a.closing || len(paths) == 0 {
		return
	}
	project := slices.ContainsFunc(paths, isProject)
	if len(paths) == 1 && project && sameProjectFile(a.projectPath, paths[0]) {
		a.pendingProject, a.pendingAssets = "", nil
		return
	}
	if a.busy() || a.waveDrag.kind != waveIdle || a.overviewDrag.active {
		for _, path := range paths {
			if isProject(path) {
				a.pendingProject = path
			} else if path != "" {
				a.pendingAssets = append(a.pendingAssets, path)
			}
		}
		return
	}
	a.pendingProject, a.pendingAssets = "", nil
	a.ensureUI()
	a.commands.Open.Set(false)
	a.add(paths)
}

func (a *app) openPendingProject() {
	path := a.pendingProject
	a.pendingProject = ""
	if path != "" {
		a.openProject(path)
	}
}

func (a *app) addPendingAssets() {
	paths := slices.Clone(a.pendingAssets)
	a.pendingAssets = nil
	if len(paths) > 0 {
		a.add(paths)
	}
}

func (a *app) requestClose() bool {
	if a.picking || a.projectSaving {
		return false
	}
	a.cancelProjectSources()
	if !a.projectDirty || a.closeApproved {
		return true
	}
	if a.cancel != nil {
		a.closePending = true
		a.cancelJob()
		return false
	}
	a.refilter = nil
	a.guardProject(func() {
		a.closeApproved = true
		a.win.Close()
	})
	return false
}

func (a *app) async(fn func()) {
	a.workers.Add(1)
	go func() {
		defer a.workers.Done()
		fn()
	}()
}

func (a *app) notice(message string) {
	a.status = message
	a.noticeText = message
	a.noticeUntil = time.Now().Add(5 * time.Second)
	a.touch()
}

func (a *app) busy() bool {
	return a.cancel != nil || a.picking || a.projectSaving || len(a.refilter) > 0 ||
		a.sourceJob && a.selected != nil && a.selected.pendingLoad
}

func (a *app) chooseFiles() {
	if a.busy() {
		return
	}
	a.pick(mygo.OpenDialogOptions{
		Parent: a.win, Title: "添加音视频", Multiple: true,
		Filters: []mygo.FileFilter{{Name: "音视频", Extensions: fileTypes}, {Name: "所有文件", Extensions: []string{"*"}}},
	}, a.add)
}

func (a *app) pick(options mygo.OpenDialogOptions, done func([]string)) {
	a.picking = true
	a.touch()
	a.async(func() {
		paths, err := mygo.Dialog.Open(options)
		a.win.Update(func() {
			a.picking = false
			if a.closing {
				return
			}
			if err != nil {
				a.status = err.Error()
			} else if len(paths) > 0 {
				done(paths)
			}
			a.touch()
		})
	})
}

func (a *app) add(paths []string) {
	if a.busy() || len(paths) == 0 {
		return
	}
	if slices.ContainsFunc(paths, isProject) {
		if len(paths) == 1 {
			a.openProject(paths[0])
		} else {
			a.status = "请一次打开一个项目"
		}
		return
	}
	if !a.validSettings() {
		return
	}
	existing := make([]importSource, len(a.assets))
	for i, item := range a.assets {
		existing[i] = importSource{item.path, item.file}
	}
	paths = slices.Clone(paths)
	ctx := a.begin("导入")
	a.async(func() {
		items, err := collectImports(ctx, existing, paths)
		a.win.Update(func() {
			if a.closing {
				return
			}
			if ctx.Err() != nil {
				a.end("已取消导入")
				return
			}
			if err != nil {
				a.end(err.Error())
				return
			}
			a.end("")
			a.addImports(items)
		})
	})
}

type importSource struct {
	path string
	file os.FileInfo
}

type fileID struct{ volume, index uint64 }

func collectImports(ctx context.Context, existing []importSource, paths []string) ([]*asset, error) {
	seen := make(map[string]bool, len(existing)+len(paths))
	// Resolve file IDs only for matching metadata, avoiding a network open
	// of every previously imported file when adding a single new source.
	pending := make(map[sourceStamp][]importSource)
	for _, src := range existing {
		seen[src.path] = true
		if src.file != nil {
			stamp := stampOf(src.file)
			pending[stamp] = append(pending[stamp], src)
		}
	}
	ids := make(map[fileID]bool)
	var items []*asset
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		file, statErr := os.Stat(abs)
		// Missing files remain visible as failed assets in the filter job.
		if statErr == nil {
			stamp := stampOf(file)
			if group, found := pending[stamp]; found {
				for _, src := range group {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					id, err := importFileID(src.path, src.file)
					if err != nil {
						if errors.Is(err, os.ErrNotExist) {
							continue
						}
						return nil, err
					}
					ids[id] = true
				}
				pending[stamp] = nil
				id, err := importFileID(abs, file)
				if err != nil {
					return nil, err
				}
				if ids[id] {
					continue
				}
				ids[id] = true
			} else {
				pending[stamp] = []importSource{{abs, file}}
			}
		}
		items = append(items, &asset{path: abs, name: filepath.Base(abs), file: file})
		if len(existing)+len(items) > maxProjectAssets {
			return nil, fmt.Errorf("项目最多包含 %d 个素材，请减少本次选择", maxProjectAssets)
		}
	}
	if len(items) == 0 {
		return nil, errors.New("所选素材已在列表中")
	}
	return items, nil
}

func (a *app) addImports(items []*asset) {
	a.assets = append(a.assets, items...)
	a.assetsChanged()
	a.markProject()
	if a.selected == nil {
		a.selectAsset(items[0])
	}
	a.filter(items)
}

func (a *app) selectAsset(item *asset) {
	if a.selected == item {
		return
	}
	a.closePreview()
	a.selected = item
	a.position, a.viewStart, a.viewLength = 0, 0, 0
	a.previewAudioOnly = false
	a.selection = timeline.Span{}
	a.waveFocused = false
	a.waveDrag, a.overviewDrag = waveGesture{}, overviewGesture{}
	a.selectionChanged()
	a.markProject()
	if item != nil && !item.offline && item.info.Duration > 0 {
		a.openPreview(item)
	}
}

func (a *app) removeSelected() {
	a.removeAsset(a.selected)
}

func (a *app) removeAsset(item *asset) {
	if item == nil || a.busy() {
		return
	}
	index := slices.Index(a.assets, item)
	if index < 0 {
		return
	}
	a.assets = slices.Concat(a.assets[:index], a.assets[index+1:])
	a.assetsChanged()
	if len(a.assets) == 0 {
		a.selectAsset(nil)
	} else {
		a.selectAsset(a.assets[min(index, len(a.assets)-1)])
	}
	a.markProject()
	a.status = ""
}

func (a *app) begin(job string) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel, a.job, a.status, a.progress = cancel, job, "", 0
	a.canceling = false
	a.stopPlayback()
	a.touch()
	return ctx
}

func (a *app) cancelJob() {
	if a.cancel == nil || a.canceling {
		return
	}
	a.canceling = true
	a.cancel()
	a.touch()
}

func (a *app) end(status string) {
	a.cancel()
	a.cancel, a.job, a.status = nil, "", status
	a.canceling = false
	a.assetsChanged()
	a.touch()
	if a.closePending {
		a.closePending = false
		a.win.Close()
	}
}

func (a *app) report() media.Progress {
	last := time.Time{}
	return func(value float64) {
		if value < 1 && time.Since(last) < 80*time.Millisecond {
			return
		}
		last = time.Now()
		a.win.Update(func() {
			if !a.closing {
				a.progress = max(a.progress, value)
				a.touch()
			}
		})
	}
}

func (a *app) validSettings() bool {
	a.ensureUI()
	_, err := a.opts.settings(0)
	a.validateSettings = err != nil
	if a.validateSettings {
		a.ui.settingsOpen.Set(true)
		a.status = "请修正过滤设置 · " + err.Error()
	}
	a.touch()
	return !a.validateSettings
}

func (a *app) requestFilter(items []*asset) {
	if a.busy() || len(items) == 0 || !a.validSettings() {
		return
	}
	if slices.ContainsFunc(items, func(item *asset) bool { return item.pendingLoad }) {
		a.status = "请等待项目素材读取完成"
		return
	}
	count := 0
	for _, item := range items {
		if item.filtered != nil && !slices.Equal(item.filtered, item.history.Clips) {
			count++
		}
	}
	if count > 0 {
		a.ensureUI()
		a.ui.settingsOpen.Set(false)
		a.refilter, a.refilterCount = slices.Clone(items), count
		a.ui.confirmRefilter.Set(true)
		a.touch()
		return
	}
	a.filter(items)
}

func (a *app) filter(items []*asset) {
	opts := a.opts
	work := make([]asset, 0, len(items))
	for _, item := range items {
		work = append(work, *item)
		item.analyzing = true
	}
	ctx := a.begin("过滤")
	a.async(func() {
		report := a.report()
		var succeeded, failed int
		for index, current := range work {
			if ctx.Err() != nil {
				break
			}
			item := items[index]
			update := func(value float64) { report((float64(index) + value) / float64(len(items))) }
			var preview func(media.Info, []timeline.Peak)
			if current.info.Duration == 0 {
				preview = func(info media.Info, peaks []timeline.Peak) {
					wave := &analysisWave{info: info, wave: timeline.BuildWaveform(peaks)}
					a.win.Update(func() {
						if !a.closing && ctx.Err() == nil && item.analyzing {
							item.pendingWave = wave
							a.touch()
						}
					})
				}
			}
			err := current.filterWithCache(ctx, opts, update, preview, a.analysisCache)
			if err != nil && ctx.Err() != nil {
				break
			}
			update(1)
			if err != nil {
				failed++
				a.win.Update(func() {
					if a.closing {
						return
					}
					item.analyzing = false
					item.pendingWave = nil
					item.issue = err.Error()
					a.assetsChanged()
					a.touch()
				})
				continue
			}
			succeeded++
			a.win.Update(func() {
				if a.closing {
					return
				}
				reload := item.info.Duration == 0 || item.offline || changed(item.file, current.file)
				if reload {
					if item == a.selected {
						a.closePreview()
					}
				}
				item.commitFilter(&current)
				a.markProject()
				a.assetsChanged()
				a.selectionChanged()
				if item == a.selected {
					a.selection = timeline.Span{}
					if reload {
						a.position, a.viewStart, a.viewLength = 0, 0, 0
						a.openPreview(item)
					}
				}
				a.touch()
			})
		}
		status := batchStatus("过滤", fmt.Sprintf("已过滤 %d 个素材", succeeded), succeeded, failed, "可查看错误详情", ctx.Err() != nil)
		a.win.Update(func() {
			if a.closing {
				return
			}
			for _, item := range items {
				item.analyzing = false
				item.pendingWave = nil
			}
			a.end(status)
		})
	})
}

func (item *asset) filter(ctx context.Context, opts filterOptions, update media.Progress, preview func(media.Info, []timeline.Peak)) error {
	return item.filterWithCache(ctx, opts, update, preview, nil)
}

func (item *asset) filterWithCache(ctx context.Context, opts filterOptions, update media.Progress, preview func(media.Info, []timeline.Peak), cache *analysisCache) error {
	before, err := os.Stat(item.path)
	if err != nil {
		return err
	}
	settings, err := opts.settings(item.automatic)
	if err != nil {
		return err
	}
	reload := item.info.Duration == 0 || changed(item.file, before)
	audio := item.audioChoice()
	var analysis media.AudioAnalysis
	var clips []timeline.Clip
	info := item.info
	if reload {
		loaded := false
		if cache != nil {
			if cached, ok := cache.loadAnalysis(item.path, stampOf(before), audio); ok && len(cached.Peaks) > 0 {
				analysis = cached
				analysis.Automatic = timeline.AutomaticThreshold(cached.Peaks)
				resolved := settings
				if settings.MinPause > 0 && len(cached.PauseWindows) > 0 {
					resolved.Threshold = analysis.Automatic
					analysis.Clips, err = media.ClipsFromPauseWindows(ctx, cached.Info, cached.PauseWindows, resolved)
				}
				loaded = err == nil && settings.MinPause > 0 && len(cached.PauseWindows) > 0
				if loaded {
					update(1)
				}
			}
		}
		if !loaded {
			analysis, err = media.AnalyzeAudioChoice(ctx, item.path, settings, update, preview, audio)
		}
		info, clips = analysis.Info, analysis.Clips
		if settings.MinPause > 0 {
			settings.Threshold = analysis.Automatic
		}
	} else {
		if settings.MinPause > 0 && len(item.pauseWindows) > 0 {
			clips, err = media.ClipsFromPauseWindows(ctx, item.info, item.pauseWindows, settings)
		} else {
			clips, err = media.DetectChoice(ctx, item.path, settings, update, audio)
		}
	}
	if err != nil {
		return err
	}
	after, err := os.Stat(item.path)
	if err != nil {
		return err
	}
	if changed(before, after) || !validProjectClips(clips, info.Duration) {
		return errors.New("素材在过滤期间已改变，请重新过滤")
	}
	var wave timeline.Waveform
	if reload {
		wave = timeline.BuildWaveform(analysis.Peaks)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if reload && cache != nil {
		cache.storeAsync(item.path, stampOf(before), media.AudioChoiceFor(analysis.Info), analysis.Info, analysis.Peaks, analysis.PauseWindows)
	}
	if reload {
		item.applyAnalysis(info, analysis.Peaks, analysis.PauseWindows, wave, analysis.Automatic)
	}
	item.file, item.settings, item.filtered = after, settings, clips
	if reload {
		item.history.Reset(clips, clips, settings, item.automatic)
	} else {
		item.history.Replace(clips, clips, settings, item.automatic)
	}
	item.legacyAudio = false
	return nil
}

func (item *asset) applyAnalysis(info media.Info, peaks []timeline.Peak, windows []media.PauseWindow, wave timeline.Waveform, automatic float64) {
	item.info, item.peaks, item.pauseWindows = info, peaks, windows
	item.waveform, item.automatic = wave, automatic
}

func (item *asset) commitFilter(current *asset) {
	item.applyAnalysis(current.info, current.peaks, current.pauseWindows, current.waveform, current.automatic)
	item.waveRevision++
	item.pendingWave = nil
	item.file, item.settings, item.history = current.file, current.settings, current.history
	item.legacyAudio = current.legacyAudio
	item.filtered, item.analyzing, item.issue, item.exportIssue = current.filtered, false, "", ""
	item.offline = false
	item.pendingLoad = false
}

func (item *asset) audioChoice() media.AudioChoice {
	if item.legacyAudio {
		return media.FirstAudioChoice()
	}
	return media.AudioChoiceFor(item.info)
}

func (item *asset) syncHistoryState() {
	item.filtered = slices.Clone(item.history.Filtered)
	item.settings = item.history.Settings
	item.automatic = item.history.Automatic
}

func (item *asset) keptDuration() int64 {
	revision := item.history.Revision()
	if item.keptValid && item.keptRevision == revision {
		return item.keptLength
	}
	var kept int64
	for _, clip := range item.history.Clips {
		if clip.Keep {
			kept += clip.End - clip.Start
		}
	}
	item.keptRevision, item.keptLength, item.keptValid = revision, kept, true
	return kept
}

func batchStatus(action, completed string, succeeded, failed int, issue string, canceled bool) string {
	switch {
	case canceled:
		completed = "已取消" + action + " · " + completed
	case failed > 0 && succeeded > 0:
		completed = action + "部分成功 · " + completed
	case failed > 0:
		completed = action + "失败 · " + completed
	}
	if failed > 0 {
		completed += fmt.Sprintf(" · %d 个素材失败 · %s", failed, issue)
	}
	return completed
}

func changed(before, after os.FileInfo) bool {
	return before == nil || after == nil || !os.SameFile(before, after) ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime())
}
