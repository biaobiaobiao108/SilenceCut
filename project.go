package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

const projectExt = ".silencecut"
const projectVersion = 2

const (
	maxProjectFileSize  = 64 << 20
	maxProjectAssets    = 4096
	maxProjectClips     = 1_000_000
	maxProjectPathBytes = 32 << 10
)

var projectTypes = []mygo.FileFilter{{Name: "SilenceCut 项目", Extensions: []string{"silencecut"}}}

var errProjectConflict = errors.New("项目文件在打开后已改变")
var errProjectTooLarge = errors.New("项目文件过大")

type sourceStamp struct {
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

func stampOf(file os.FileInfo) sourceStamp {
	if file == nil {
		return sourceStamp{}
	}
	return sourceStamp{file.Size(), file.ModTime().UTC()}
}

type projectAsset struct {
	Path        string            `json:"path"`
	Source      sourceStamp       `json:"source"`
	Info        media.Info        `json:"media"`
	Automatic   float64           `json:"automatic_threshold"`
	Settings    timeline.Settings `json:"settings"`
	Filtered    []timeline.Clip   `json:"filtered"`
	Clips       []timeline.Clip   `json:"clips"`
	LegacyAudio bool              `json:"legacy_audio,omitempty"`
}

type projectDocument struct {
	Version         int            `json:"version"`
	Project         string         `json:"recover_project,omitempty"`
	BaseRevision    string         `json:"recover_revision,omitempty"`
	Assets          []projectAsset `json:"assets"`
	Preset          string         `json:"preset"`
	Level           string         `json:"level"`
	Before          string         `json:"before"`
	After           string         `json:"after"`
	Ends            bool           `json:"only_ends"`
	OriginalPreview bool           `json:"original_preview"`
	Selected        int            `json:"selected"`
	Position        int64          `json:"position"`
	ViewStart       int64          `json:"view_start"`
	ViewLength      int64          `json:"view_length"`
	Selection       timeline.Span  `json:"selection"`
	optionsRepaired bool
}

func (a *app) snapshot(path string) projectDocument {
	opts := a.projectOptions()
	doc := projectDocument{
		Version: projectVersion, Preset: opts.preset, Level: opts.level, Before: opts.before, After: opts.after,
		Ends: opts.ends, OriginalPreview: a.originalPreview,
		Selected: slices.Index(a.assets, a.selected), Position: a.position, ViewStart: a.viewStart, ViewLength: a.viewLength,
		Selection: a.selection,
	}
	for _, item := range a.assets {
		source := item.path
		if path != "" {
			if relative, err := filepath.Rel(filepath.Dir(path), source); err == nil {
				source = relative
			}
		}
		identity := item.source
		if item.file != nil {
			identity = stampOf(item.file)
		}
		doc.Assets = append(doc.Assets, projectAsset{
			Path: filepath.ToSlash(source), Source: identity, Info: item.info, Automatic: item.automatic,
			Settings: item.settings, Filtered: slices.Clone(item.filtered), Clips: slices.Clone(item.history.Clips),
			LegacyAudio: item.legacyAudio && item.info.AudioTrackID == 0,
		})
	}
	return doc
}

func writeProject(path string, doc projectDocument) error {
	_, err := saveProjectFile(path, doc, replaceProject)
	return err
}

type projectSizeWriter struct {
	remaining int64
}

func (w *projectSizeWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errProjectTooLarge
	}
	w.remaining -= int64(len(p))
	return len(p), nil
}

func saveProjectFile(path string, doc projectDocument, publish func(string, string) error) (string, error) {
	if err := validProjectDocument(doc); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".silencecut-project-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	digest := sha256.New()
	limit := &projectSizeWriter{remaining: maxProjectFileSize}
	encoder := json.NewEncoder(io.MultiWriter(limit, f, digest))
	encoder.SetIndent("", "  ")
	err = encoder.Encode(doc)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err := publish(f.Name(), path); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

func readProject(path string) (projectDocument, error) {
	doc, _, err := readProjectVersion(path)
	return doc, err
}

func readProjectVersion(path string) (projectDocument, string, error) {
	var doc projectDocument
	f, err := os.Open(path)
	if err != nil {
		return doc, "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return doc, "", err
	}
	if info.Size() > maxProjectFileSize {
		return doc, "", errProjectTooLarge
	}
	digest := sha256.New()
	limited := &io.LimitedReader{R: f, N: maxProjectFileSize + 1}
	decoder := json.NewDecoder(io.TeeReader(limited, digest))
	if err := decoder.Decode(&doc); err != nil {
		if limited.N == 0 {
			return doc, "", errProjectTooLarge
		}
		return doc, "", err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		if limited.N == 0 {
			return doc, "", errProjectTooLarge
		}
		return doc, "", errors.New("项目文件含有多余内容")
	}
	if limited.N == 0 {
		return doc, "", errProjectTooLarge
	}
	if doc.Version != 1 && doc.Version != projectVersion {
		return doc, "", fmt.Errorf("不支持项目文件版本 %d", doc.Version)
	}
	if err := validProjectLimits(doc); err != nil {
		return doc, "", err
	}
	legacy := doc.Version == 1
	doc.Version = projectVersion
	for i := range doc.Assets {
		item := &doc.Assets[i]
		item.LegacyAudio = (legacy || item.LegacyAudio) && item.Info.AudioTrackID == 0
	}
	doc.optionsRepaired = normalizeProjectOptions(&doc)
	if err := validProjectDocument(doc); err != nil {
		return doc, "", err
	}
	return doc, fmt.Sprintf("%x", digest.Sum(nil)), nil
}

func validProjectLimits(doc projectDocument) error {
	if len(doc.Assets) > maxProjectAssets {
		return fmt.Errorf("项目素材数量超过 %d 个", maxProjectAssets)
	}
	for i, item := range doc.Assets {
		if len(item.Path) > maxProjectPathBytes {
			return fmt.Errorf("素材 %d 的路径过长", i+1)
		}
		if len(item.Clips) > maxProjectClips || len(item.Filtered) > maxProjectClips {
			return fmt.Errorf("素材 %s 的区间数量超过 %d 个", item.Path, maxProjectClips)
		}
	}
	return nil
}

func validProjectAsset(item projectAsset) error {
	if item.Path == "" || item.Info.Duration < 0 || item.Info.Duration > int64((1<<63-1)/time.Microsecond) ||
		item.Info.Duration > 0 && (item.Info.Rate <= 0 || item.Info.Channels <= 0) ||
		!validProjectClips(item.Clips, item.Info.Duration) || !validProjectClips(item.Filtered, item.Info.Duration) {
		return fmt.Errorf("素材记录无效 · %s", item.Path)
	}
	return nil
}

func normalizeProjectOptions(doc *projectDocument) bool {
	if doc.Preset != "自定义" {
		return false
	}
	options := filterOptions{preset: doc.Preset, level: doc.Level, before: doc.Before, after: doc.After, ends: doc.Ends}
	_, issues := options.custom()
	if issues[0] == "" && issues[1] == "" && issues[2] == "" {
		return false
	}
	defaults := defaultFilterOptions()
	if issues[0] != "" {
		doc.Level = defaults.level
	}
	if issues[1] != "" {
		doc.Before = defaults.before
	}
	if issues[2] != "" {
		doc.After = defaults.after
	}
	return true
}

func validProjectDocument(doc projectDocument) error {
	if err := validProjectLimits(doc); err != nil {
		return err
	}
	for _, item := range doc.Assets {
		if err := validProjectAsset(item); err != nil {
			return err
		}
	}
	if !slices.Contains(presets, doc.Preset) {
		return fmt.Errorf("项目过滤预设无效 · %s", doc.Preset)
	}
	options := filterOptions{preset: doc.Preset, level: doc.Level, before: doc.Before, after: doc.After, ends: doc.Ends}
	if _, err := options.settings(0); err != nil {
		return fmt.Errorf("项目过滤设置无效 · %w", err)
	}
	if len(doc.Assets) == 0 {
		if doc.Selected != -1 {
			return fmt.Errorf("项目素材选择无效 · %d", doc.Selected)
		}
		if doc.Position != 0 || doc.ViewStart != 0 || doc.ViewLength != 0 || doc.Selection != (timeline.Span{}) {
			return errors.New("空项目的编辑位置无效")
		}
		return nil
	}
	if doc.Selected < 0 || doc.Selected >= len(doc.Assets) {
		return fmt.Errorf("项目素材选择无效 · %d", doc.Selected)
	}
	duration := doc.Assets[doc.Selected].Info.Duration
	if doc.Position < 0 || doc.Position > duration ||
		doc.ViewStart < 0 || doc.ViewStart > duration ||
		doc.ViewLength < 0 || doc.ViewLength > duration-doc.ViewStart {
		return errors.New("项目编辑位置超出素材范围")
	}
	if doc.Selection != (timeline.Span{}) &&
		(doc.Selection.Start < 0 || doc.Selection.End <= doc.Selection.Start || doc.Selection.End > duration) {
		return errors.New("项目选区超出素材范围")
	}
	return nil
}

func replaceProjectVersion(from, path, revision string) error {
	if revision == "" {
		return errProjectConflict
	}
	lock, err := lockProjectSave(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := projectRevision(path)
	if errors.Is(err, os.ErrNotExist) {
		return errProjectConflict
	}
	if err != nil {
		return err
	}
	if current != revision {
		return errProjectConflict
	}
	return replaceProject(from, path)
}

func projectRevision(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return "", err
	}
	if info.Size() > maxProjectFileSize {
		f.Close()
		return "", errProjectTooLarge
	}
	limited := &io.LimitedReader{R: f, N: maxProjectFileSize + 1}
	_, err = io.Copy(digest, limited)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if limited.N == 0 {
		return "", errProjectTooLarge
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

func validProjectClips(clips []timeline.Clip, duration int64) bool {
	var end int64
	for i, clip := range clips {
		if clip.Start != end || clip.End <= end || clip.End > duration || i > 0 && clips[i-1].Keep == clip.Keep {
			return false
		}
		end = clip.End
	}
	return end == duration
}

type projectState struct {
	projectPath     string
	projectRevision string
	projectDirty    bool
	projectEpoch    uint64
	projectVersion  uint64
	projectSaving   bool
	savePending     bool
	savePendingCall func()
	savedOpts       filterOptions
	projectNotice   string
	closeApproved   bool
	closePending    bool
	recovery        *recoveryFile
	recoveryAt      time.Time
	recoveryWriting bool
	recoveryPending bool
	recoverySeq     uint64
	sourceSeq       uint64
	sourceCancel    context.CancelFunc
	sourceJob       bool
	sourceSelected  bool
	sourceProgress  float64
}

func (a *app) markProject() {
	if _, err := a.opts.settings(0); err == nil {
		a.savedOpts = a.opts
	}
	if a.projectPath != "" || len(a.assets) > 0 || a.projectDirty {
		a.projectDirty = true
		a.projectVersion++
		a.scheduleRecovery()
	}
	a.touch()
}

func (a *app) projectOptions() filterOptions {
	if a.savedOpts.preset != "" {
		return a.savedOpts
	}
	if _, err := a.opts.settings(0); err == nil {
		return a.opts
	}
	return defaultFilterOptions()
}

func (a *app) scheduleRecovery() {
	if a.projectDirty && a.recovery != nil && a.recoveryAt.IsZero() {
		a.recoveryAt = time.Now().Add(time.Second)
	}
}

func (a *app) recoveryTickOnce() {
	if a.recoveryAt.IsZero() {
		return
	}
	if delay := time.Until(a.recoveryAt); delay > 0 {
		return
	}
	a.recoveryAt = time.Time{}
	if a.recovery == nil || !a.projectDirty {
		return
	}
	if a.recoveryWriting {
		a.recoveryPending = true
		return
	}
	a.startAsyncRecovery()
}

func (a *app) recoverySnapshot() projectDocument {
	doc := a.snapshot("")
	doc.Project = a.projectPath
	doc.BaseRevision = a.projectRevision
	return doc
}

func (a *app) startAsyncRecovery() {
	r := a.recovery
	doc := a.recoverySnapshot()
	target := r.file.Name() + projectExt
	gen := r.gen.Load()
	a.recoveryWriting = true
	a.recoverySeq++
	seq := a.recoverySeq
	a.async(func() {
		err := r.writeSnapshot(target, doc, gen)
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			a.recoveryWriting = false
			if a.closing {
				return
			}
			if err != nil && a.recoverySeq == seq {
				a.status = "无法写入恢复快照 · " + err.Error()
			}
			if a.recoveryPending && a.projectDirty {
				a.recoveryPending = false
				a.scheduleRecovery()
			}
			a.touch()
		})
	})
}

func (a *app) writeRecovery() error {
	if a.recovery == nil || !a.projectDirty {
		return nil
	}
	return a.recovery.writeSnapshot(a.recovery.file.Name()+projectExt, a.recoverySnapshot(), a.recovery.gen.Load())
}

func (a *app) clearRecovery() {
	a.recoveryAt = time.Time{}
	a.recoveryPending = false
	a.recoverySeq++
	if a.recovery != nil {
		a.recovery.clear()
	}
}

func removeRecovery(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Print(err)
	}
}

type recoveryFile struct {
	file     *os.File
	modified time.Time
	mu       sync.Mutex
	gen      atomic.Uint64
}

func (r *recoveryFile) snapshotPath() string {
	if r == nil || r.file == nil {
		return ""
	}
	return r.file.Name() + projectExt
}

func (r *recoveryFile) writeSnapshot(target string, doc projectDocument, gen uint64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil || r.gen.Load() != gen {
		return nil
	}
	if err := writeProject(target, doc); err != nil {
		return err
	}
	if info, err := os.Stat(target); err == nil {
		r.modified = info.ModTime()
	}
	return nil
}

func (r *recoveryFile) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gen.Add(1)
	if r.file != nil {
		removeRecovery(r.file.Name() + projectExt)
	}
}

func openRecoveryAt(dir string) (*recoveryFile, []*recoveryFile, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	type candidate struct {
		path string
		info os.FileInfo
	}
	var snapshots []candidate
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "session-") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if strings.HasSuffix(path, projectExt) {
			info, statErr := os.Stat(path)
			if statErr == nil {
				snapshots = append(snapshots, candidate{path, info})
			}
			continue
		}
		if _, statErr := os.Stat(path + projectExt); !errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		f, openErr := os.OpenFile(path, os.O_RDWR, 0600)
		if openErr != nil {
			continue
		}
		if tryFileLock(f) == nil {
			f.Close()
			removeRecovery(path)
		} else {
			f.Close()
		}
	}
	slices.SortFunc(snapshots, func(a, b candidate) int {
		return b.info.ModTime().Compare(a.info.ModTime())
	})
	var previous []*recoveryFile
	for _, snapshot := range snapshots {
		// Older builds could leave a valid snapshot after deleting its lock file.
		f, err := os.OpenFile(strings.TrimSuffix(snapshot.path, projectExt), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			continue
		}
		if err := tryFileLock(f); err != nil {
			f.Close()
			continue
		}
		previous = append(previous, &recoveryFile{file: f, modified: snapshot.info.ModTime()})
	}
	f, err := os.CreateTemp(dir, "session-*")
	if err == nil {
		err = tryFileLock(f)
	}
	if err != nil {
		if f != nil {
			f.Close()
			removeRecovery(f.Name())
		}
		return nil, previous, err
	}
	return &recoveryFile{file: f}, previous, nil
}

func (r *recoveryFile) close(discard bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return
	}
	r.gen.Add(1)
	path := r.file.Name()
	if discard {
		removeRecovery(path + projectExt)
	}
	r.file.Close()
	r.file = nil
	if _, err := os.Stat(path + projectExt); errors.Is(err, os.ErrNotExist) {
		removeRecovery(path)
	}
}

func closeRecoveries(items []*recoveryFile, discard bool) {
	for _, item := range items {
		item.close(discard)
	}
}

func (a *app) offerRecoveries(previous []*recoveryFile) {
	a.offerRecoveryAt(previous, 0, 0)
}

func (a *app) offerRecoveryAt(previous []*recoveryFile, index, damaged int) {
	for index < len(previous) {
		candidate := previous[index]
		doc, err := readProject(candidate.snapshotPath())
		if err != nil {
			candidate.close(false)
			damaged++
			a.status = "恢复快照已损坏并保留 · " + err.Error()
			index++
			continue
		}
		project := doc.Project
		if project == "" {
			project = "未命名项目"
		}
		detail := fmt.Sprintf("%s\n修改时间：%s\n项目路径：%s", filepath.Base(project),
			candidate.modified.Local().Format("2006-01-02 15:04"), project)
		if doc.optionsRepaired {
			detail += "\n过滤设置草稿已恢复为默认值"
		}
		a.projectPrompt("恢复上次编辑？", detail, []string{"恢复", "丢弃", "稍后"}, func(choice int) {
			rest := previous[index+1:]
			switch choice {
			case 0:
				a.loadProject(doc, doc.Project, doc.BaseRevision, true)
				keep := a.recovery == nil || a.writeRecovery() != nil
				candidate.close(!keep)
				closeRecoveries(rest, false)
				if keep {
					a.projectNotice = strings.TrimPrefix(a.projectNotice+" · 原恢复快照已保留", " · ")
				}
			case 1:
				candidate.close(true)
				a.offerRecoveryAt(rest, 0, damaged)
			case 2:
				candidate.close(false)
				closeRecoveries(rest, false)
				a.status = "恢复快照已保留，稍后再次启动时可以处理"
			default:
				candidate.close(false)
				closeRecoveries(rest, false)
			}
		})
		return
	}
	if damaged > 0 {
		a.status = fmt.Sprintf("%d 个恢复快照已损坏并保留", damaged)
	}
}

func (a *app) projectPrompt(message, detail string, buttons []string, done func(int)) {
	a.picking = true
	a.touch()
	a.async(func() {
		result, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: a.win, Type: mygo.MessageQuestion, Title: title, Message: message, Detail: detail,
			Buttons: buttons, DefaultButton: 0, CancelButton: len(buttons) - 1,
		})
		a.win.Update(func() {
			defer a.touch()
			a.picking = false
			if a.closing {
				return
			}
			if err != nil {
				a.status = err.Error()
				done(-1)
				return
			}
			done(result.Button)
		})
	})
}

func (a *app) guardProject(done func()) {
	if !a.projectDirty {
		done()
		return
	}
	a.projectPrompt("保存当前项目？", "当前项目有未保存的改动。", []string{"保存", "不保存", "取消"}, func(choice int) {
		switch choice {
		case 0:
			a.chooseSaveProject(done)
		case 1:
			done()
		}
	})
}

func (a *app) canSaveProject() bool {
	return !a.closing && !a.busy() && (a.projectPath != "" || len(a.assets) > 0 || a.projectDirty)
}

func (a *app) chooseSaveProject(done func()) {
	if !a.canSaveProject() {
		return
	}
	if a.projectPath != "" {
		a.saveProjectAsync(a.projectPath, false, func(err error) {
			switch {
			case errors.Is(err, errProjectConflict):
				a.projectPrompt("项目文件已改变", "当前编辑仍在工作区。请另存为新项目。", []string{"另存为…", "取消"}, func(choice int) {
					if choice == 0 {
						a.chooseNewProjectPath(done)
					}
				})
			case err != nil:
				a.status = "无法保存项目 · " + err.Error()
			case done != nil:
				done()
			}
		})
		return
	}
	a.chooseNewProjectPath(done)
}

func (a *app) saveProjectAsync(path string, create bool, done func(error)) {
	if a.projectSaving {
		a.savePending = true
		a.savePendingCall = func() { a.saveProjectAsync(path, create, done) }
		return
	}
	path, err := filepath.Abs(path)
	if err != nil {
		if done != nil {
			done(err)
		}
		return
	}
	epoch, version := a.projectEpoch, a.projectVersion
	doc := a.snapshot(path)
	expectedRevision := a.projectRevision
	publish := createProject
	if !create {
		publish = func(from, to string) error {
			return replaceProjectVersion(from, to, expectedRevision)
		}
	}
	a.projectSaving = true
	a.touch()
	a.async(func() {
		revision, err := saveProjectFile(path, doc, publish)
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			a.projectSaving = false
			saved := false
			if !a.closing && err == nil && a.applySavedProject(epoch, version, path, revision) {
				if a.projectDirty {
					a.status = "项目在保存期间有新改动，请再次保存"
				} else {
					saved = true
					a.notice("已保存项目 · " + filepath.Base(path))
				}
			} else if !a.closing && err != nil && !errors.Is(err, errProjectConflict) {
				a.status = "无法保存项目 · " + err.Error()
			}
			if done != nil && (err != nil || saved) {
				done(err)
			}
			if a.savePending {
				next := a.savePendingCall
				a.savePending, a.savePendingCall = false, nil
				next()
			}
			a.touch()
		})
	})
}

func (a *app) saveProject(path string, create bool) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	publish := createProject
	if !create {
		publish = func(from, to string) error {
			return replaceProjectVersion(from, to, a.projectRevision)
		}
	}
	revision, err := saveProjectFile(path, a.snapshot(path), publish)
	if err != nil {
		return err
	}
	a.finishProjectSave(path, revision)
	return nil
}

func (a *app) saveProjectAs(path, overwriteRevision string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	revision, err := saveProjectFile(path, a.snapshot(path), func(from, to string) error {
		return publishProjectAs(from, to, overwriteRevision)
	})
	if err != nil {
		return err
	}
	a.finishProjectSave(path, revision)
	return nil
}

func (a *app) saveProjectAsAsync(path, overwriteRevision string, done func(error)) {
	if a.projectSaving {
		a.savePending = true
		a.savePendingCall = func() { a.saveProjectAsAsync(path, overwriteRevision, done) }
		return
	}
	path, err := filepath.Abs(path)
	if err != nil {
		if done != nil {
			done(err)
		}
		return
	}
	epoch, version := a.projectEpoch, a.projectVersion
	doc := a.snapshot(path)
	a.projectSaving = true
	a.touch()
	a.async(func() {
		revision, err := saveProjectFile(path, doc, func(from, to string) error {
			return publishProjectAs(from, to, overwriteRevision)
		})
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			a.projectSaving = false
			saved := false
			if !a.closing && err == nil && a.applySavedProject(epoch, version, path, revision) {
				if a.projectDirty {
					a.status = "项目在保存期间有新改动，请再次保存"
				} else {
					saved = true
					a.notice("已保存项目 · " + filepath.Base(path))
				}
			} else if !a.closing && err != nil {
				a.status = "无法保存项目 · " + err.Error()
			}
			if done != nil && (err != nil || saved) {
				done(err)
			}
			if a.savePending {
				next := a.savePendingCall
				a.savePending, a.savePendingCall = false, nil
				next()
			}
			a.touch()
		})
	})
}

func (a *app) applySavedProject(epoch, version uint64, path, revision string) bool {
	if epoch != a.projectEpoch {
		return false
	}
	a.projectPath, a.projectRevision = path, revision
	if version == a.projectVersion {
		a.projectDirty = false
		a.clearRecovery()
	}
	a.refreshProjectTitle()
	return true
}

func publishProjectAs(from, to, overwriteRevision string) error {
	if overwriteRevision == "" {
		err := createProject(from, to)
		if errors.Is(err, os.ErrExist) {
			return errProjectConflict
		}
		return err
	}
	return replaceProjectVersion(from, to, overwriteRevision)
}

func (a *app) finishProjectSave(path, revision string) {
	a.projectPath, a.projectRevision, a.projectDirty = path, revision, false
	a.clearRecovery()
	a.refreshProjectTitle()
	a.status = "已保存项目 · " + filepath.Base(path)
}

func (a *app) chooseNewProjectPath(done func()) {
	if !a.canSaveProject() {
		return
	}
	defaultPath := "未命名" + projectExt
	if a.projectPath != "" {
		defaultPath = strings.TrimSuffix(a.projectPath, filepath.Ext(a.projectPath)) + " 副本" + projectExt
	}
	a.picking = true
	a.touch()
	a.async(func() {
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent: a.win, Title: "保存项目", DefaultPath: defaultPath, Filters: projectTypes,
		})
		a.win.Update(func() {
			defer a.touch()
			a.picking = false
			if a.closing {
				return
			}
			if err != nil {
				a.status = err.Error()
			} else if path != "" {
				a.saveNewProjectPath(path, done)
			}
		})
	})
}

func projectSavePath(path string) string {
	if !isProject(path) {
		return path + projectExt
	}
	return path
}

func (a *app) saveNewProjectPath(selected string, done func()) {
	path := projectSavePath(selected)
	appended := path != selected
	a.picking = true
	a.touch()
	a.async(func() {
		revision := ""
		exists := false
		var err error
		if _, statErr := os.Stat(path); statErr == nil {
			exists = true
			revision, err = projectRevision(path)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			err = statErr
		}
		a.win.Update(func() {
			defer a.touch()
			a.picking = false
			if a.closing {
				return
			}
			if err != nil {
				a.status = "无法保存项目 · " + err.Error()
				return
			}
			finish := func() { a.finishProjectAs(path, revision, done) }
			if exists && appended {
				a.projectPrompt("覆盖已有项目？", filepath.Base(path)+" 已存在，保存会替换其中内容。",
					[]string{"覆盖", "取消"}, func(choice int) {
						if choice == 0 {
							finish()
						}
					})
				return
			}
			finish()
		})
	})
}

func (a *app) finishProjectAs(path, revision string, done func()) {
	a.saveProjectAsAsync(path, revision, func(err error) {
		if err == nil && done != nil {
			done()
		}
	})
}

func isProject(path string) bool { return strings.EqualFold(filepath.Ext(path), projectExt) }

func sameProjectFile(current, path string) bool {
	if current == "" {
		return false
	}
	if absolute, err := filepath.Abs(path); err == nil && absolute == current {
		return true
	}
	loaded, err := os.Stat(current)
	if err != nil {
		return false
	}
	target, err := os.Stat(path)
	return err == nil && os.SameFile(loaded, target)
}

func (a *app) chooseOpenProject() {
	if a.busy() {
		return
	}
	a.pick(mygo.OpenDialogOptions{Parent: a.win, Title: "打开项目", Filters: projectTypes}, func(paths []string) {
		a.openProject(paths[0])
	})
}

func (a *app) openProject(path string) {
	if a.busy() {
		return
	}
	path, err := filepath.Abs(path)
	if err != nil {
		a.status = "无法打开项目 · " + err.Error()
		a.touch()
		return
	}
	a.guardProject(func() {
		a.readAndLoadProject(path, false)
	})
}

func (a *app) readAndLoadProject(path string, recovered bool) {
	a.picking = true
	a.touch()
	a.async(func() {
		doc, revision, err := readProjectVersion(path)
		a.win.Update(func() {
			defer a.touch()
			a.picking = false
			if a.closing {
				return
			}
			if err != nil {
				a.status = "无法打开项目 · " + err.Error()
				return
			}
			a.loadProject(doc, path, revision, recovered)
		})
	})
}

func (a *app) openProjectNow(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	doc, revision, err := readProjectVersion(path)
	if err != nil {
		return err
	}
	a.loadProject(doc, path, revision, false)
	return nil
}

func (a *app) refreshProjectTitle() {
	if a.win == nil {
		return
	}
	if a.projectPath != "" {
		a.win.SetTitle(title + " · " + filepath.Base(a.projectPath))
	} else {
		a.win.SetTitle(title)
	}
}

func (a *app) loadProject(doc projectDocument, path, revision string, recovered bool) {
	a.cancelProjectSources()
	a.closePreview()
	a.clearRecovery()
	a.previewAudioOnly = false
	a.validateSettings = false
	a.ensureUI()
	a.ui.settingsOpen.Set(false)
	a.projectPath, a.projectRevision, a.projectDirty = path, revision, recovered
	a.projectEpoch++
	a.projectVersion++
	a.refreshProjectTitle()
	a.assets, a.selected = nil, nil
	a.opts = filterOptions{preset: doc.Preset, level: doc.Level, before: doc.Before, after: doc.After, ends: doc.Ends}
	a.savedOpts = a.opts
	a.syncUISignals()
	a.projectNotice = ""
	if doc.optionsRepaired {
		a.projectNotice = "过滤设置草稿无效，已恢复为默认值"
	}
	a.originalPreview = doc.OriginalPreview
	a.selection, a.waveFocused, a.waveDrag, a.overviewDrag = timeline.Span{}, false, waveGesture{}, overviewGesture{}
	for _, saved := range doc.Assets {
		source := filepath.FromSlash(saved.Path)
		if !filepath.IsAbs(source) {
			source = filepath.Join(filepath.Dir(path), source)
		}
		item := &asset{
			path: source, name: filepath.Base(source), source: saved.Source, info: saved.Info,
			automatic: saved.Automatic, settings: saved.Settings, filtered: saved.Filtered,
			history: timeline.History{
				Clips: saved.Clips, Filtered: saved.Filtered, Settings: saved.Settings, Automatic: saved.Automatic,
			},
			offline: true, pendingLoad: true, issue: "待读取素材", legacyAudio: saved.LegacyAudio,
		}
		a.assets = append(a.assets, item)
	}
	if len(a.assets) > 0 {
		a.selected = a.assets[max(0, min(len(a.assets)-1, doc.Selected))]
	}
	a.position, a.viewStart, a.viewLength = 0, 0, 0
	if a.selected != nil {
		duration := a.selected.info.Duration
		a.position = min(duration, max(0, doc.Position))
		a.viewLength = min(duration, max(0, doc.ViewLength))
		a.viewStart = min(max(0, duration-a.detailLength(duration)), max(0, doc.ViewStart))
		if doc.Selection.Start >= 0 && doc.Selection.End > doc.Selection.Start && doc.Selection.End <= duration {
			a.selection = doc.Selection
		}
	}
	if len(a.assets) > 0 {
		a.resumeProjectSources()
	} else {
		a.status = "已打开项目"
		if a.projectNotice != "" {
			a.status += " · " + a.projectNotice
			a.projectNotice = ""
		}
	}
	a.assetsChanged()
	a.selectionChanged()
	a.touch()
}

func (a *app) resumeProjectSources() {
	if a.sourceJob {
		return
	}
	var pending []*asset
	for _, item := range a.assets {
		if item.pendingLoad {
			pending = append(pending, item)
		}
	}
	if len(pending) > 0 {
		a.loadProjectSources(projectSourceOrder(pending, a.selected), "")
	}
}

func projectSourceOrder(items []*asset, selected *asset) []*asset {
	order := slices.Clone(items)
	if i := slices.Index(order, selected); i > 0 {
		order = append([]*asset{selected}, slices.Delete(order, i, i+1)...)
	}
	return order
}

// A relink accepts a new source explicitly. Its clock must match the saved
// cuts. A separate refilter action can replace cuts for a changed duration.
func (a *app) loadProjectSources(items []*asset, relink string) {
	a.cancelProjectSources()
	if len(items) == 0 {
		return
	}
	for _, item := range items {
		item.pendingLoad = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.sourceCancel = cancel
	a.sourceSeq++
	seq := a.sourceSeq
	a.sourceJob = true
	a.sourceSelected = slices.Contains(items, a.selected) && a.selected != nil && a.selected.pendingLoad
	a.sourceProgress = 0
	a.assetsChanged()
	a.selectionChanged()
	a.touch()
	a.async(func() {
		var bad int
		for i, item := range items {
			if ctx.Err() != nil {
				break
			}
			source := item.path
			if relink != "" {
				source = relink
			}
			file, info, peaks, windows, relinkAutomatic, err := inspectProjectSourceCached(ctx, source, item.source, item.info, relink != "", item.legacyAudio, func(f float64) {
				a.win.Update(func() {
					if !a.closing && a.sourceSeq == seq {
						a.sourceProgress = (float64(i) + f) / float64(len(items))
						a.touch()
					}
				})
			}, a.analysisCache)
			if ctx.Err() != nil {
				break
			}
			if err != nil {
				bad++
			}
			wave := timeline.BuildWaveform(peaks)
			a.win.Update(func() {
				if a.closing || a.sourceSeq != seq {
					return
				}
				item.pendingLoad = false
				if err != nil {
					item.issue, item.offline = err.Error(), true
				} else {
					item.path, item.name, item.file, item.source = source, filepath.Base(source), file, stampOf(file)
					automatic := item.automatic
					if relink != "" {
						automatic = relinkAutomatic
					}
					item.applyAnalysis(info, peaks, windows, wave, automatic)
					item.waveRevision++
					item.legacyAudio = false
					item.issue, item.offline, item.exportIssue = "", false, ""
					if len(item.history.Clips) == 0 {
						// A crash may interrupt the first analysis; mark it retryable.
						item.info = media.Info{}
						item.issue = "首次过滤未完成，请重新过滤"
					}
					if relink != "" {
						item.history.Automatic = automatic
						a.markProject()
					}
				}
				a.sourceProgress = (float64(i) + 1) / float64(len(items))
				if a.sourceSelected && a.selected == item && !item.pendingLoad {
					if !item.offline && item.info.Duration > 0 {
						a.openPreview(item)
					}
				}
				if a.selected == item && a.player == nil && !item.offline && item.info.Duration > 0 {
					a.openPreview(item)
				}
				a.assetsChanged()
				a.selectionChanged()
				a.touch()
			})
		}
		a.win.Update(func() {
			if a.closing || a.sourceSeq != seq {
				return
			}
			a.sourceJob = false
			a.sourceSelected = false
			a.sourceCancel = nil
			if a.player == nil && a.selected != nil && a.selected.file != nil && !a.selected.offline &&
				a.selected.info.Duration > 0 {
				a.openPreview(a.selected)
			}
			status := "已读取项目素材"
			if ctx.Err() != nil {
				status = "已取消读取项目素材"
			} else if bad > 0 {
				status = fmt.Sprintf("%d 个素材需要重新定位", bad)
			}
			if a.projectNotice != "" {
				status += " · " + a.projectNotice
				a.projectNotice = ""
			}
			if a.cancel == nil {
				a.status = status
			}
			a.touch()
		})
	})
}

func (a *app) cancelProjectSources() {
	a.sourceSeq++
	a.sourceJob = false
	a.sourceSelected = false
	a.sourceProgress = 0
	if a.sourceCancel != nil {
		a.sourceCancel()
		a.sourceCancel = nil
	}
	a.touch()
}

func inspectProjectSource(ctx context.Context, source string, expectedStamp sourceStamp, expected media.Info, relink, legacyAudio bool, progress media.Progress) (os.FileInfo, media.Info, []timeline.Peak, []media.PauseWindow, float64, error) {
	return inspectProjectSourceCached(ctx, source, expectedStamp, expected, relink, legacyAudio, progress, nil)
}

func inspectProjectSourceCached(ctx context.Context, source string, expectedStamp sourceStamp, expected media.Info, relink, legacyAudio bool, progress media.Progress, cache *analysisCache) (os.FileInfo, media.Info, []timeline.Peak, []media.PauseWindow, float64, error) {
	before, err := os.Stat(source)
	if err == nil && !relink && expectedStamp != (sourceStamp{}) && stampOf(before) != expectedStamp {
		err = errors.New("源文件已改变，请重新定位")
	}
	var analysis media.AudioAnalysis
	if err == nil {
		audio := media.AudioChoiceFor(expected)
		if legacyAudio {
			audio = media.FirstAudioChoice()
		}
		analysis, err = cache.waveformAnalysis(ctx, source, before, progress, audio)
	}
	if err != nil {
		return nil, media.Info{}, nil, nil, 0, err
	}
	after, err := os.Stat(source)
	if err != nil {
		return nil, media.Info{}, nil, nil, 0, err
	}
	if changed(before, after) {
		return nil, media.Info{}, nil, nil, 0, errors.New("素材在读取期间已改变，请重新定位")
	}
	info, peaks := analysis.Info, analysis.Peaks
	if expected.Duration != 0 && (info.Duration != expected.Duration || info.Video != expected.Video ||
		info.Rate != expected.Rate || info.Channels != expected.Channels ||
		!legacyAudio && expected.AudioTrackID != 0 && info.AudioTrackID != expected.AudioTrackID) {
		return nil, media.Info{}, nil, nil, 0, errors.New("素材参数与项目不同")
	}
	var automatic float64
	if relink {
		automatic = timeline.AutomaticThreshold(peaks)
	}
	return after, info, peaks, analysis.PauseWindows, automatic, nil
}

func (a *app) relinkProjectSource(item *asset) {
	if a.busy() {
		return
	}
	a.pick(mygo.OpenDialogOptions{Parent: a.win, Title: "重新定位素材", DefaultPath: item.path,
		Filters: []mygo.FileFilter{{Name: "音视频", Extensions: fileTypes}}}, func(paths []string) {
		path := paths[0]
		file, err := os.Stat(path)
		if err != nil {
			a.status = err.Error()
			return
		}
		relink := func() { a.loadProjectSources([]*asset{item}, path) }
		if stampOf(file) == item.source {
			relink()
			return
		}
		a.projectPrompt("使用这个素材？", "文件与原素材的记录不同。若时长一致，项目将保留现有切点。", []string{"使用并保留切点", "取消"}, func(choice int) {
			if choice == 0 {
				relink()
			}
		})
	})
}
