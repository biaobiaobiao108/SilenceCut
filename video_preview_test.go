package main

import (
	"image"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

type testPreviewPlayer struct {
	at        time.Duration
	playing   bool
	deferSeek bool
	seeks     []time.Duration
}

func (p *testPreviewPlayer) Position() time.Duration { return p.at }
func (p *testPreviewPlayer) Seek(at time.Duration) {
	p.seeks = append(p.seeks, at)
	if !p.deferSeek {
		p.at = at
	}
}
func (p *testPreviewPlayer) Playing() bool { return p.playing }
func (p *testPreviewPlayer) Play()         { p.playing = true }
func (p *testPreviewPlayer) Pause()        { p.playing = false }
func (p *testPreviewPlayer) Close()        { p.playing = false }

func TestVideoScrubCoalescesAndSeeksFinalPosition(t *testing.T) {
	item := &asset{info: media.Info{Duration: 10 * timeline.Second, Video: true}}
	p := &testPreviewPlayer{deferSeek: true}
	a := &app{selected: item, previewState: previewState{player: p}, timelineState: timelineState{waveDrag: waveGesture{kind: wavePlayhead}}}
	start := time.Now()
	a.updateWaveDrag(start, item, 100, 1000, item.info.Duration, true)
	a.updateWaveDrag(start.Add(15*time.Millisecond), item, 150, 1000, item.info.Duration, true)
	a.updateWaveDrag(start.Add(40*time.Millisecond), item, 200, 1000, item.info.Duration, true)
	if a.position != 2*timeline.Second || len(p.seeks) != 1 {
		t.Fatalf("intermediate drag: position %d, seeks %v", a.position, p.seeks)
	}
	p.at = time.Second
	a.seekDraggedPosition(start.Add(50*time.Millisecond), false)
	if len(p.seeks) != 2 || p.seeks[1] != 2*time.Second {
		t.Fatalf("seek after the previous one lands without further pointer input: %v", p.seeks)
	}
	a.updateWaveDrag(start.Add(70*time.Millisecond), item, 300, 1000, item.info.Duration, true)
	a.seekDraggedPosition(start.Add(50*time.Millisecond+scrubSeekTimeout), false)
	a.updateWaveDrag(start.Add(time.Second), item, 400, 1000, item.info.Duration, false)
	if len(p.seeks) != 4 || p.seeks[2] != 3*time.Second || p.seeks[3] != 4*time.Second {
		t.Fatalf("timeout and final seeks: %v", p.seeks)
	}
}

func TestOriginalVideoUsesSourceClock(t *testing.T) {
	s := timeline.Second
	item := &asset{
		info: media.Info{Duration: 9 * s, Video: true},
		history: timeline.History{Clips: []timeline.Clip{
			{Span: timeline.Span{End: s}, Keep: true},
			{Span: timeline.Span{Start: s, End: 9 * s}},
		}},
	}
	p := &testPreviewPlayer{}
	a := &app{selected: item, previewState: previewState{player: p}}
	a.originalPreview = true
	a.togglePlay()
	p.at = 3 * time.Second
	if !a.updatePlaybackPosition() || a.position != 3*s {
		t.Fatalf("original playback should play removed intervals, got %d", a.position)
	}
}

func TestOriginalPreviewStartsInsideRemovedInterval(t *testing.T) {
	s := timeline.Second
	item := &asset{
		info: media.Info{Duration: 9 * s, Video: true},
		history: timeline.History{Clips: []timeline.Clip{
			{Span: timeline.Span{End: s}, Keep: true},
			{Span: timeline.Span{Start: s, End: 9 * s}},
		}},
	}
	p := &testPreviewPlayer{at: time.Second}
	a := &app{selected: item, previewState: previewState{player: p, originalPreview: true}, timelineState: timelineState{position: 3 * s}}
	a.togglePlay()
	if !p.Playing() || len(p.seeks) != 1 || p.seeks[0] != 3*time.Second {
		t.Fatalf("original playback did not start in the removed interval: playing=%t seeks=%v", p.Playing(), p.seeks)
	}
}

func TestVideoPreviewAppearsAfterPlayerAdoption(t *testing.T) {
	source, err := filepath.Abs(filepath.Join("scripts", "fixtures", "smoke.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	info, peaks, err := media.WaveformChoice(t.Context(), source, func(float64) {}, media.AudioChoiceFor(media.Info{}))
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ui.NewVideoPlayer(&previewVideoDecoder{frame: image.NewRGBA(image.Rect(0, 0, 16, 16))})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.SetMuted(true)
	p.Pause()
	item := &asset{
		name: filepath.Base(source), path: source, file: file, info: info, peaks: peaks,
		waveform: timeline.BuildWaveform(peaks),
		history:  timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: info.Duration}, Keep: true}}},
	}
	a := &app{assets: []*asset{item}, selected: item, opts: defaultFilterOptions()}
	view := ui.NewTester(a.view, 1180, 790)
	view.Frame()

	a.player, a.video, a.previewSince = p, p, time.Now()
	a.previewChanged()
	a.touch()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		view.Frame()
		if err := p.Err(); err != nil {
			t.Fatal(err)
		}
		if p.Ready() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("video preview did not attach the adopted player")
}

type previewVideoDecoder struct {
	frame image.Image
	done  bool
}

func (d *previewVideoDecoder) Next() (ui.VideoFrame, error) {
	if d.done {
		return ui.VideoFrame{}, io.EOF
	}
	d.done = true
	return ui.VideoFrame{Image: d.frame, Duration: time.Second}, nil
}

func (d *previewVideoDecoder) Rewind() error {
	d.done = false
	return nil
}
