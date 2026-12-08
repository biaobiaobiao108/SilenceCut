package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"

	"silencecut/internal/timeline"
)

type previewState struct {
	previewSeq                int
	originalPreview           bool
	previewAudioOnly          bool
	previewWarning            string
	player                    player
	video                     *ui.VideoPlayer
	videoNext                 *ui.VideoPlayer
	videoNextAt               int64
	previewIssue              string
	previewCancel             context.CancelFunc
	previewSince, videoSeekAt time.Time
	wasPlaying                bool
}

func (a *app) closePreview() {
	a.releaseMinimizedVideo()
	if a.previewCancel != nil {
		a.previewCancel()
		a.previewCancel = nil
	}
	a.previewSeq++
	active := a.player
	if active != nil {
		active.Close()
	}
	if a.video != nil && active != player(a.video) {
		a.video.Close()
	}
	if a.videoNext != nil && a.videoNext != a.video && active != player(a.videoNext) {
		a.videoNext.Close()
	}
	a.player, a.video, a.videoNext, a.videoNextAt, a.previewIssue = nil, nil, nil, 0, ""
	a.previewChanged()
	a.previewWarning = ""
	a.previewSince, a.videoSeekAt = time.Time{}, time.Time{}
	a.wasPlaying = false
}

func (a *app) openPreview(item *asset) {
	if item == nil || item.offline {
		return
	}
	var clips []timeline.Clip
	if !a.originalPreview {
		clips = item.history.Clips
	}
	a.startPreview(item, clips, false)
}

func (a *app) startPreview(item *asset, clips []timeline.Clip, playAfterLoad bool) {
	path, file, videoMode := item.path, item.file, item.info.Video && !a.previewAudioOnly
	audio := item.audioChoice()
	clips = slices.Clone(clips)
	a.closePreview()
	if item.info.Video && !item.info.AudioDefault {
		a.previewWarning = "系统视频预览无法选择项目音轨"
	}
	seq, win := a.previewSeq, a.win
	ctx, cancel := context.WithCancel(context.Background())
	a.previewCancel = cancel
	a.async(func() {
		var p player
		var videoPlayer *ui.VideoPlayer
		err := checkPreviewSource(path, file)
		if err == nil && ctx.Err() == nil {
			if videoMode {
				videoPlayer, err = video.Open(path)
				if err == nil {
					p = videoPlayer
				}
			} else {
				p, err = openAudioPreviewContext(ctx, path, clips, audio)
			}
			if err == nil {
				err = checkPreviewSource(path, file)
			}
		}
		adopted := false
		apply := func() {
			if a.closing || seq != a.previewSeq || ctx.Err() != nil {
				return
			}
			if err != nil {
				a.previewCancel = nil
				a.previewIssue = err.Error()
				return
			}
			adopted = true
			a.player, a.video = p, videoPlayer
			if videoPlayer != nil {
				videoPlayer.Pause()
				a.previewSince = time.Now()
			} else {
				a.seek(a.position)
			}
			a.previewChanged()
			if playAfterLoad {
				a.togglePlay()
			}
		}
		if win == nil {
			apply()
		} else {
			mygo.RunOnMain(func() {
				apply()
				a.syncPreviewThumbBar()
				a.touch()
			})
		}
		if !adopted {
			cancel()
			if p != nil {
				p.Close()
			}
		} else if videoPlayer != nil && !a.originalPreview && slices.ContainsFunc(clips, func(clip timeline.Clip) bool { return !clip.Keep }) {
			a.loadVideoNext(seq, path, file)
		}
	})
}

func (a *app) loadVideoNext(seq int, path string, file os.FileInfo) {
	a.async(func() {
		if err := checkPreviewSource(path, file); err != nil {
			return
		}
		next, err := video.Open(path)
		if err != nil {
			return
		}
		adopted := false
		mygo.RunOnMain(func() {
			if a.closing || seq != a.previewSeq || a.video == nil || a.player != a.video || a.videoNext != nil {
				return
			}
			if err := checkPreviewSource(path, file); err != nil {
				return
			}
			adopted = true
			next.Pause()
			next.SetMuted(true)
			a.videoNext = next
			a.previewChanged()
			a.preloadVideoNext(a.position)
		})
		if !adopted {
			next.Close()
		}
	})
}

func checkPreviewSource(path string, expected os.FileInfo) error {
	current, err := os.Stat(path)
	if err != nil {
		return err
	}
	if changed(expected, current) {
		return errors.New("素材已改变，请先重新过滤")
	}
	return nil
}

func (a *app) seek(position int64) {
	if a.selected == nil {
		return
	}
	a.position = max(0, min(position, a.selected.info.Duration))
	a.videoNextAt = 0
	if a.videoNext != nil {
		a.videoNext.Pause()
		a.videoNext.SetMuted(true)
	}
	if a.player == nil || a.video != nil && !a.video.Ready() {
		return
	}
	if a.previewUsesVideoClock() {
		a.videoSeekAt = time.Now()
	}
	a.player.Seek(time.Duration(a.position) * time.Microsecond)
}

func (a *app) togglePlay() {
	defer a.touch()
	if !a.previewPlayable() {
		return
	}
	if a.player.Playing() {
		a.player.Pause()
		a.updatePlaybackPosition()
		a.scheduleRecovery()
		return
	}
	clips := a.selected.history.Clips
	target := a.position
	if !a.originalPreview {
		var ok bool
		if target, ok = nextRetained(clips, target); !ok {
			if target, ok = nextRetained(clips, 0); !ok {
				return
			}
		}
	} else if target >= a.selected.info.Duration {
		target = 0
	}
	if !a.selected.info.Video && !a.prepareAudioPlayback(clips) {
		return
	}
	if item := a.selected; item.file != nil {
		if err := checkPreviewSource(item.path, item.file); err != nil {
			a.closePreview()
			a.previewIssue = err.Error()
			return
		}
	}
	if a.video != nil && a.player == a.video && a.video.Ended() ||
		target != a.player.Position().Microseconds() && (target != a.position || a.videoSeekAt.IsZero()) {
		a.seek(target)
	}
	a.position = target
	a.followPlayhead()
	a.player.Play()
	a.wasPlaying = a.player.Playing()
	a.preloadVideoNext(target)
}

func (a *app) preloadVideoNext(at int64) {
	// Park a muted second system player at the next retained clip so the cut
	// swaps players instead of waiting for a native seek.
	if a.videoNext == nil || a.video == nil || a.player != a.video || a.originalPreview {
		return
	}
	cut, ok := upcomingVideoCut(a.selected.history.Clips, at)
	if !ok {
		return
	}
	target, ok := nextRetained(a.selected.history.Clips, cut.Start)
	if !ok || target == a.videoNextAt {
		return
	}
	a.videoNext.Pause()
	a.videoNext.SetMuted(true)
	a.videoNext.Seek(time.Duration(target) * time.Microsecond)
	a.videoNextAt = target
}

func (a *app) switchVideoPreview(target int64) bool {
	next := a.videoNext
	if next == nil || a.video == nil || a.player != a.video || a.videoNextAt != target || next.Err() != nil {
		return false
	}
	muted := a.video.Muted()
	a.video.Pause()
	a.video.SetMuted(true)
	next.Pause()
	next.SetMuted(muted)
	a.player, a.videoNext, a.video = next, a.video, next
	a.videoNextAt = 0
	a.videoSeekAt = time.Now()
	next.Play()
	a.previewChanged()
	return true
}

func (a *app) prepareAudioPlayback(clips []timeline.Clip) bool {
	cut, edited := a.player.(*auditionPlayer)
	if a.originalPreview && !edited || !a.originalPreview && edited && slices.Equal(cut.clips, clips) {
		return true
	}
	if a.originalPreview {
		clips = nil
	}
	a.startPreview(a.selected, clips, true)
	return false
}

func (a *app) setPreviewMode(original bool) {
	playing := a.player != nil && a.player.Playing()
	if playing {
		a.player.Pause()
		a.updatePlaybackPosition()
		a.scheduleRecovery()
	}
	a.originalPreview = original
	a.markProject()
	if playing {
		if _, ok := nextRetained(a.selected.history.Clips, a.position); original || ok {
			a.togglePlay()
		}
	}
}

func (a *app) previewControlsReady() bool {
	return !a.closing && !a.busy() && a.waveDrag.kind == waveIdle && !a.overviewDrag.active &&
		a.selected != nil && a.selected.info.Duration > 0 && !a.selected.offline &&
		a.player != nil && (a.video == nil || a.video.Ready())
}

func (a *app) previewPlayable() bool {
	return a.previewControlsReady() && (a.player.Playing() || a.originalPreview ||
		slices.ContainsFunc(a.selected.history.Clips, func(clip timeline.Clip) bool { return clip.Keep }))
}

func (a *app) stopPreviewAndRewind() {
	if a.previewControlsReady() {
		a.stopPlayback()
		a.viewStart = 0
		a.seek(0)
		a.touch()
	}
}

func nextRetained(clips []timeline.Clip, at int64) (int64, bool) {
	i := clipAt(clips, at)
	if i < len(clips) && !clips[i].Keep {
		i++
	}
	if i < len(clips) && clips[i].Keep {
		return max(at, clips[i].Start), true
	}
	return 0, false
}

const previewTickInterval = 16 * time.Millisecond

func (a *app) previewUsesVideoClock() bool {
	return a.selected != nil && a.selected.info.Video && !a.previewAudioOnly &&
		(a.video == nil || a.player == a.video)
}

func (a *app) togglePreviewAudioOnly() {
	item := a.selected
	if item == nil || !item.info.Video {
		return
	}
	playing := a.player != nil && a.player.Playing()
	if playing {
		a.player.Pause()
		a.updatePlaybackPosition()
		a.scheduleRecovery()
	}
	a.previewAudioOnly = !a.previewAudioOnly
	var clips []timeline.Clip
	if !a.originalPreview {
		clips = item.history.Clips
	}
	a.startPreview(item, clips, playing)
	a.touch()
}

func (a *app) nextPreviewTick() time.Duration {
	delay := previewTickInterval
	if a.previewUsesVideoClock() && !a.originalPreview && a.videoSeekAt.IsZero() {
		if cut, ok := upcomingVideoCut(a.selected.history.Clips, a.position); ok {
			delay = min(delay, time.Duration(cut.Start-a.position)*time.Microsecond)
		}
	}
	return delay
}

func upcomingVideoCut(clips []timeline.Clip, at int64) (timeline.Span, bool) {
	i := clipAt(clips, at)
	if i+1 < len(clips) && clips[i].Keep && !clips[i+1].Keep {
		return clips[i+1].Span, true
	}
	return timeline.Span{}, false
}

func (a *app) updatePlaybackPosition() bool {
	if a.player == nil {
		return false
	}
	playing := a.player.Playing()
	if !playing && !a.wasPlaying {
		return false
	}
	wasPlaying := a.wasPlaying
	a.wasPlaying = playing
	position := max(0, min(a.player.Position().Microseconds(), a.selected.info.Duration))
	if !a.videoSeekAt.IsZero() {
		// Native seeks can report the previous timestamp until the decoder lands.
		elapsed := time.Since(a.videoSeekAt)
		delta := position - a.position
		if delta < -1_000 || delta > elapsed.Microseconds()+100_000 {
			if elapsed < 2*time.Second {
				return playing
			}
			a.stopPlayback()
			a.videoSeekAt = time.Time{}
			a.status = "视频定位超时，请重新定位后播放"
			return false
		}
		a.videoSeekAt = time.Time{}
	}
	usesVideoClock := a.previewUsesVideoClock()
	if usesVideoClock {
		position = max(a.position, position)
	}
	if usesVideoClock && !a.originalPreview {
		clips := a.selected.history.Clips
		if len(clips) > 0 {
			cutPosition := position
			// A short cut can fit between UI updates, so seek before entering it.
			if playing {
				if cut, ok := upcomingVideoCut(clips, position); ok &&
					cut.End-cut.Start <= previewTickInterval.Microseconds() &&
					cut.Start-position <= previewTickInterval.Microseconds() {
					cutPosition = cut.Start
				}
			}
			last := clips[len(clips)-1]
			if !last.Keep && cutPosition >= last.Start {
				a.stopPlayback()
				a.seek(last.Start)
				position, playing = last.Start, false
			} else if playing {
				if target, ok := nextRetained(clips, cutPosition); ok && target > cutPosition {
					if !a.switchVideoPreview(target) {
						a.seek(target)
					}
					position = target
					a.preloadVideoNext(target)
				}
			}
		}
	}
	a.position = position
	if !a.overviewDrag.active {
		a.followPlayhead()
	}
	if wasPlaying && !playing {
		a.scheduleRecovery()
	}
	return playing
}

func (a *app) previewNextDelay() (time.Duration, bool) {
	if a.player == nil && a.video == nil {
		return 0, false
	}
	if a.video != nil {
		if !a.video.Ready() {
			return 100 * time.Millisecond, true
		}
		if !a.video.Playing() && !a.videoSeekAt.IsZero() && time.Since(a.videoSeekAt) < time.Second {
			return previewTickInterval, true
		}
	}
	if a.player != nil && (a.player.Playing() || a.wasPlaying) {
		return a.nextPreviewTick(), true
	}
	if a.waveDrag.moved && (a.waveDrag.kind == wavePlayhead || a.waveDrag.kind == waveScrub) && a.position != a.waveDrag.end {
		return previewTickInterval, true
	}
	return 0, false
}

func (a *app) previewTickOnce() {
	now := time.Now()
	if a.videoNext != nil && a.videoNext.Err() != nil {
		next := a.videoNext
		a.videoNext, a.videoNextAt = nil, 0
		next.Close()
		a.previewChanged()
	}
	if a.video != nil {
		var issue string
		if err := a.video.Err(); err != nil {
			issue = err.Error()
		} else if !a.video.Ready() {
			if !a.previewSince.IsZero() && now.Sub(a.previewSince) > 5*time.Second {
				issue = "打开原片超时"
			}
		} else if !a.previewSince.IsZero() {
			a.previewSince = time.Time{}
			if a.selected != nil {
				if err := checkPreviewSource(a.selected.path, a.selected.file); err != nil {
					issue = err.Error()
				} else if a.position > 0 {
					a.seek(a.position)
				}
			}
		}
		if issue != "" {
			a.closePreview()
			a.previewIssue = "无法播放原片 · " + issue
			a.notice(a.previewIssue)
		} else if a.video.Ready() {
			drag := &a.waveDrag
			if drag.moved && (drag.kind == wavePlayhead || drag.kind == waveScrub) && a.position != drag.end {
				a.seekDraggedPosition(now, false)
			}
		}
	} else if preview, ok := a.player.(interface{ Err() error }); ok {
		if err := preview.Err(); err != nil {
			a.closePreview()
			a.previewIssue = err.Error()
			a.notice(a.previewIssue)
		}
	}
	a.updatePlaybackPosition()
}
