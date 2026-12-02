package main

import (
	"bytes"
	"context"
	"image/color"
	"image/png"
	"log"
	"runtime"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"silencecut/internal/timeline"
)

type previewThumbState struct {
	playing, playEnabled, stopEnabled bool
}

type previewThumbBar struct {
	last             previewThumbState
	installed        bool
	icons            [3][]byte
	tick             *time.Timer
	videoAudioCancel context.CancelFunc
}

func (a *app) previewThumbState() previewThumbState {
	return previewThumbState{
		playing:     a.loadingMinimizedVideo() || a.player != nil && a.player.Playing(),
		playEnabled: a.previewPlayable(),
		stopEnabled: a.previewControlsReady(),
	}
}

func (a *app) syncPreviewThumbBar() {
	if runtime.GOOS != "windows" || a.win == nil || a.closing {
		return
	}
	bar := &a.thumbBar
	state := a.previewThumbState()
	a.syncBackgroundPreview(state.playing)
	if bar.installed && state == bar.last {
		return
	}
	if bar.icons[0] == nil {
		var icons [3][]byte
		for i, icon := range []*ui.SVG{iconPlay, iconPause, iconStop} {
			var buf bytes.Buffer
			// A neutral midtone stays readable on both Windows taskbar themes.
			if err := png.Encode(&buf, icon.Image(32, 32, color.Gray{Y: 116})); err != nil {
				log.Print(err)
				return
			}
			icons[i] = buf.Bytes()
		}
		bar.icons = icons
	}
	playIcon, label := bar.icons[0], "播放"
	if state.playing {
		playIcon, label = bar.icons[1], "暂停"
	}
	stopIcon := bar.icons[2]
	if bar.installed {
		stopIcon = nil
		if state.playing == bar.last.playing {
			playIcon = nil
		}
	}
	err := a.win.SetThumbBar([]mygo.ThumbButton{
		{Icon: playIcon, ToolTip: label, Disabled: !state.playEnabled, Click: func(*mygo.ThumbButton, *mygo.Window) {
			if a.previewThumbState().playEnabled {
				switch {
				case a.loadingMinimizedVideo():
					a.releaseMinimizedVideo()
				case a.win.IsMinimized() && a.video != nil && a.player == a.video && !a.video.Playing():
					a.startMinimizedVideo()
				default:
					a.togglePlay()
				}
				a.syncPreviewThumbBar()
				a.win.Invalidate()
			}
		}},
		{Icon: stopIcon, ToolTip: "停止并回到开头", Disabled: !state.stopEnabled, Click: func(*mygo.ThumbButton, *mygo.Window) {
			if a.previewThumbState().stopEnabled {
				if a.loadingMinimizedVideo() {
					a.releaseMinimizedVideo()
				}
				a.stopPreviewAndRewind()
				a.syncPreviewThumbBar()
				a.win.Invalidate()
			}
		}},
	})
	if err != nil {
		log.Printf("无法更新 Windows 任务栏试听按钮: %v", err)
		return
	}
	bar.installed, bar.last = true, state
}

func (a *app) loadingMinimizedVideo() bool {
	return a.thumbBar.videoAudioCancel != nil && a.player == a.video
}

func (a *app) minimizePreview() {
	if a.video != nil && a.previewControlsReady() && a.video.Playing() {
		a.togglePlay()
		a.startMinimizedVideo()
	}
	a.syncPreviewThumbBar()
}

// Media Foundation can wait for a visible frame before it starts the clock.
// While minimized, use the same audio preview used for audio-only sources.
func (a *app) startMinimizedVideo() {
	if a.thumbBar.videoAudioCancel != nil {
		return
	}
	item := a.selected
	path, file := item.path, item.file
	var clips []timeline.Clip
	if !a.originalPreview {
		clips = slices.Clone(item.history.Clips)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.thumbBar.videoAudioCancel = cancel
	a.async(func() {
		var audio player
		err := checkPreviewSource(path, file)
		if err == nil {
			audio, err = openAudioPreviewContext(ctx, path, clips, item.audioChoice())
		}
		adopted := false
		mygo.RunOnMain(func() {
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				a.releaseMinimizedVideo()
				a.status = "无法在任务栏试听 · " + err.Error()
			} else {
				adopted = true
				a.player = audio
				a.videoSeekAt = time.Time{}
				a.togglePlay()
			}
			a.syncPreviewThumbBar()
			a.win.Invalidate()
		})
		if !adopted && audio != nil {
			audio.Close()
		}
	})
}

func (a *app) releaseMinimizedVideo() {
	if cancel := a.thumbBar.videoAudioCancel; cancel != nil {
		cancel()
		a.thumbBar.videoAudioCancel = nil
		if a.player != a.video {
			a.player.Close()
			a.player = a.video
			a.wasPlaying = false
		}
	}
}

func (a *app) restorePreview() {
	a.stopBackgroundPreview()
	if a.thumbBar.videoAudioCancel != nil {
		resume := a.loadingMinimizedVideo() || a.player.Playing()
		a.updatePlaybackPosition()
		a.releaseMinimizedVideo()
		a.seek(a.position)
		if resume {
			a.togglePlay()
		}
	}
	a.syncPreviewThumbBar()
	a.win.Invalidate()
}

func (a *app) stopBackgroundPreview() {
	if tick := a.thumbBar.tick; tick != nil {
		tick.Stop()
		a.thumbBar.tick = nil
	}
}

func (a *app) syncBackgroundPreview(playing bool) {
	if !a.win.IsMinimized() || !playing && !a.wasPlaying && !a.busy() {
		a.stopBackgroundPreview()
		return
	}
	if a.thumbBar.tick != nil {
		return
	}
	// MyGo defers view frames while minimized, including the normal playhead
	// updates and the refresh that changes the taskbar button after playback ends.
	delay := 100 * time.Millisecond
	if playing || a.wasPlaying {
		delay = a.nextPreviewTick()
	}
	var tick *time.Timer
	tick = time.AfterFunc(max(delay, time.Millisecond), func() {
		mygo.RunOnMain(func() {
			if a.thumbBar.tick != tick {
				return
			}
			a.thumbBar.tick = nil
			if a.closing || !a.win.IsMinimized() {
				return
			}
			if preview, ok := a.player.(interface{ Err() error }); ok && a.player != a.video {
				if err := preview.Err(); err != nil {
					if a.video == nil {
						a.closePreview()
						a.previewIssue = err.Error()
					} else {
						a.stopPlayback()
						a.releaseMinimizedVideo()
						a.status = "无法在任务栏试听 · " + err.Error()
					}
				}
			}
			a.updatePlaybackPosition()
			a.syncPreviewThumbBar()
		})
	})
	a.thumbBar.tick = tick
}
