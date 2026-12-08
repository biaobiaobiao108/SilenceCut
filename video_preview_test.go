package main

import (
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func BenchmarkNativeVideoSeek(b *testing.B) {
	if os.Getenv("SILENCECUT_BENCH_PREVIEW") != "1" {
		b.Skip("set SILENCECUT_BENCH_PREVIEW=1 to measure the platform player")
	}
	source := filepath.Join(b.TempDir(), "long-gop.mp4")
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i",
		"color=red:s=640x360:r=30:d=6", "-f", "lavfi", "-i", "color=blue:s=640x360:r=30:d=6",
		"-filter_complex", "concat=n=2:v=1:a=0", "-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-g", "360", "-sc_threshold", "0", source).CombinedOutput()
	if err != nil {
		b.Fatalf("fixture: %v\n%s", err, out)
	}
	p, err := video.Open(source)
	if err != nil {
		b.Fatal(err)
	}
	defer p.Close()
	p.Pause()
	b.ReportAllocs()
	view := ui.NewTester(func() { ui.Video(p).Style(style.Width(style.Fill), style.Height(style.Fill)) }, 320, 180)
	hasFrame := func(blue bool) bool {
		view.Frame()
		if !p.Ready() {
			return false
		}
		px := view.Image().RGBAAt(160, 90)
		if blue {
			return px.B > 180 && px.R < 50
		}
		return px.R > 180 && px.B < 50
	}
	wait := func(b *testing.B, blue bool) {
		b.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !hasFrame(blue) {
			if err := p.Err(); err != nil {
				b.Fatal(err)
			}
			if time.Now().After(deadline) {
				b.Fatalf("timed out waiting for blue=%t, position=%v, ready=%t", blue, p.Position(), p.Ready())
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait(b, false)
	b.Run("paused", func(b *testing.B) {
		blue := true
		var latencies []time.Duration
		for b.Loop() {
			at := 2 * time.Second
			if blue {
				at = 8 * time.Second
			}
			started := time.Now()
			p.Seek(at)
			wait(b, blue)
			latencies = append(latencies, time.Since(started))
			blue = !blue
		}
		reportP95(b, latencies)
	})
	b.Run("scrub-final-frame", func(b *testing.B) {
		item := &asset{info: media.Info{Duration: 12 * timeline.Second, Video: true}}
		a := &app{selected: item, previewState: previewState{player: p, video: p}}
		blue := true
		var latencies []time.Duration
		for b.Loop() {
			b.StopTimer()
			origin, target := 2, 8
			if !blue {
				origin, target = target, origin
			}
			p.Seek(time.Duration(origin) * time.Second)
			wait(b, !blue)
			a.position = int64(origin) * timeline.Second
			a.waveDrag = waveGesture{kind: wavePlayhead, end: a.position}
			for _, offset := range []int{1, 2, 3, 4, 5} {
				if !blue {
					offset += 6
				}
				a.updateWaveDrag(time.Now(), item, float32(offset*100), 1200, item.info.Duration, true)
				hasFrame(!blue)
				time.Sleep(seekInterval)
			}
			b.StartTimer()
			started := time.Now()
			a.updateWaveDrag(time.Now(), item, float32(target*100), 1200, item.info.Duration, false)
			wait(b, blue)
			latencies = append(latencies, time.Since(started))
			blue = !blue
		}
		reportP95(b, latencies)
	})
	b.Run("playing-cut", func(b *testing.B) {
		item := &asset{
			info: media.Info{Duration: 12 * timeline.Second, Video: true},
			history: timeline.History{Clips: []timeline.Clip{
				{Span: timeline.Span{End: 5_750_000}, Keep: true},
				{Span: timeline.Span{Start: 5_750_000, End: 8_000_000}},
				{Span: timeline.Span{Start: 8_000_000, End: 12_000_000}, Keep: true},
			}},
		}
		a := &app{selected: item, previewState: previewState{player: p, video: p}}
		var latencies []time.Duration
		for b.Loop() {
			p.Pause()
			p.Seek(5500 * time.Millisecond)
			wait(b, false)
			a.position, a.videoSeekAt = 5_500_000, time.Time{}
			p.Play()
			deadline := time.Now().Add(3 * time.Second)
			for a.videoSeekAt.IsZero() {
				hasFrame(false)
				a.updatePlaybackPosition()
				if time.Now().After(deadline) {
					b.Fatalf("filtered playback did not reach the cut, position=%v", p.Position())
				}
				time.Sleep(time.Millisecond)
			}
			started := time.Now()
			wait(b, true)
			latencies = append(latencies, time.Since(started))
		}
		p.Pause()
		reportP95(b, latencies)
	})
	b.Run("playing-cut-preloaded", func(b *testing.B) {
		active, err := video.Open(source)
		if err != nil {
			b.Fatal(err)
		}
		defer active.Close()
		next, err := video.Open(source)
		if err != nil {
			b.Fatal(err)
		}
		defer next.Close()
		active.Pause()
		next.Pause()
		next.SetMuted(true)
		item := &asset{
			name: "preview.mp4", path: source,
			info: media.Info{Duration: 12 * timeline.Second, Video: true},
			history: timeline.History{Clips: []timeline.Clip{
				{Span: timeline.Span{End: 5_750_000}, Keep: true},
				{Span: timeline.Span{Start: 5_750_000, End: 8_000_000}},
				{Span: timeline.Span{Start: 8_000_000, End: 12 * timeline.Second}, Keep: true},
			}},
		}
		a := &app{
			opts: defaultFilterOptions(), assets: []*asset{item}, selected: item,
			previewState: previewState{player: active, video: active, videoPreloads: []videoPreload{{player: next}}},
		}
		view := ui.NewTester(a.view, 1180, 790)
		a.previewChanged()
		view.Frame()
		hasFrame := func(blue bool) bool {
			view.Frame()
			if !a.video.Ready() {
				return false
			}
			image := view.Image()
			var matches int
			for y := image.Bounds().Min.Y; y < image.Bounds().Max.Y; y += 8 {
				for x := image.Bounds().Min.X; x < image.Bounds().Max.X; x += 8 {
					px := image.RGBAAt(x, y)
					if blue && px.B > 180 && px.R < 50 || !blue && px.R > 180 && px.B < 50 {
						matches++
					}
				}
			}
			return matches > 20
		}
		wait := func(b *testing.B, blue bool) {
			b.Helper()
			deadline := time.Now().Add(3 * time.Second)
			for !hasFrame(blue) {
				if err := a.video.Err(); err != nil {
					b.Fatal(err)
				}
				if time.Now().After(deadline) {
					b.Fatalf("timed out waiting for blue=%t, position=%v, ready=%t", blue, a.video.Position(), a.video.Ready())
				}
				time.Sleep(time.Millisecond)
			}
		}
		var latencies []time.Duration
		for b.Loop() {
			active.Pause()
			next.Pause()
			active.SetMuted(false)
			next.SetMuted(true)
			a.player, a.video = active, active
			a.videoPreloads = []videoPreload{{player: next}}
			a.previewChanged()
			view.Frame()
			active.Seek(5500 * time.Millisecond)
			wait(b, false)
			next.Seek(8 * time.Second)
			a.videoPreloads[0].target = 8 * timeline.Second
			a.videoPreloads[0].phase = videoPreloadReady
			deadline := time.Now().Add(time.Second)
			for !next.Ready() && time.Now().Before(deadline) {
				view.Frame()
				time.Sleep(time.Millisecond)
			}
			a.position, a.videoSeekAt = 5_500_000, time.Time{}
			active.Play()
			deadline = time.Now().Add(3 * time.Second)
			var started time.Time
			for a.video != next {
				hasFrame(false)
				a.updatePlaybackPosition()
				if started.IsZero() && active.Position().Microseconds() >= 5_750_000 {
					started = time.Now()
				}
				if time.Now().After(deadline) {
					b.Fatalf("filtered playback did not reach the cut, position=%v", active.Position())
				}
				time.Sleep(time.Millisecond)
			}
			if started.IsZero() {
				started = time.Now()
			}
			wait(b, true)
			latencies = append(latencies, time.Since(started))
		}
		active.Pause()
		next.Pause()
		reportP95(b, latencies)
	})
}

func reportP95(b *testing.B, values []time.Duration) {
	b.Helper()
	if len(values) == 0 {
		return
	}
	slices.Sort(values)
	index := (len(values)*95 + 99) / 100
	b.ReportMetric(float64(values[index-1])/float64(time.Millisecond), "p95-ms")
}

func BenchmarkLongVideoFilteredCut(b *testing.B) {
	if os.Getenv("SILENCECUT_BENCH_PREVIEW") != "1" {
		b.Skip("set SILENCECUT_BENCH_PREVIEW=1 to measure the platform player")
	}
	source := filepath.Join(b.TempDir(), "long.mp4")
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i",
		"color=red:s=320x180:r=30:d=94", "-f", "lavfi", "-i", "color=blue:s=320x180:r=30:d=26",
		"-filter_complex", "concat=n=2:v=1:a=0", "-c:v", "libx264", "-preset", "ultrafast",
		"-pix_fmt", "yuv420p", "-g", "300", "-sc_threshold", "0", source).CombinedOutput()
	if err != nil {
		b.Fatalf("fixture: %v\n%s", err, out)
	}
	active, err := video.Open(source)
	if err != nil {
		b.Fatal(err)
	}
	defer active.Close()
	next, err := video.Open(source)
	if err != nil {
		b.Fatal(err)
	}
	defer next.Close()
	active.Pause()
	next.Pause()
	next.SetMuted(true)
	s := timeline.Second
	item := &asset{name: "long.mp4", path: source, info: media.Info{Duration: 120 * s, Video: true}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{End: 92 * s}, Keep: true},
		{Span: timeline.Span{Start: 92 * s, End: 94 * s}},
		{Span: timeline.Span{Start: 94 * s, End: 120 * s}, Keep: true},
	}}}
	a := &app{opts: defaultFilterOptions(), assets: []*asset{item}, selected: item,
		previewState: previewState{player: active, video: active, videoPreloads: []videoPreload{{player: next}}}}
	view := ui.NewTester(a.view, 1180, 790)
	a.previewChanged()
	view.Frame()
	frame := func() bool {
		view.Frame()
		img := view.Image()
		matches := 0
		for y := 0; y < img.Bounds().Max.Y; y += 8 {
			for x := 0; x < img.Bounds().Max.X; x += 8 {
				px := img.RGBAAt(x, y)
				if px.B > 180 && px.R < 50 {
					matches++
				}
			}
		}
		return matches > 20
	}
	var times []time.Duration
	var switches int
	for b.Loop() {
		b.StopTimer()
		active.Pause()
		next.Pause()
		a.player, a.video = active, active
		a.videoPreloads = []videoPreload{{player: next}}
		a.previewChanged()
		view.Frame()
		deadline := time.Now().Add(5 * time.Second)
		for !active.Ready() && time.Now().Before(deadline) {
			view.Frame()
			time.Sleep(time.Millisecond)
		}
		if !active.Ready() {
			b.Fatal("player did not become ready")
		}
		a.seek(90 * s)
		a.preloadVideoPreloads(90 * s)
		a.videoSeekAt = time.Time{}
		active.Play()
		b.StartTimer()
		var cut time.Time
		measured := false
		deadline = time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			blue := frame()
			a.previewTickOnce()
			if cut.IsZero() && a.position >= 94*s {
				cut = time.Now()
				if a.video == next {
					switches++
				}
			}
			if !cut.IsZero() && blue {
				times = append(times, time.Since(cut))
				measured = true
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if cut.IsZero() || !measured {
			b.Fatal("cut or target frame did not appear")
		}
	}
	reportP95(b, times)
	b.ReportMetric(float64(switches)/float64(len(times)), "preloaded/cut")
}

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

func TestFilteredVideoSkipsRemovedRangesInSource(t *testing.T) {
	s := timeline.Second
	item := &asset{info: media.Info{Duration: 9 * s, Video: true}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{End: s}},
		{Span: timeline.Span{Start: s, End: 3 * s}, Keep: true},
		{Span: timeline.Span{Start: 3 * s, End: 5 * s}},
		{Span: timeline.Span{Start: 5 * s, End: 7 * s}, Keep: true},
		{Span: timeline.Span{Start: 7 * s, End: 9 * s}},
	}}}
	p := &testPreviewPlayer{}
	a := &app{selected: item, previewState: previewState{player: p}}
	a.togglePlay()
	if !p.Playing() || p.at != time.Second || a.position != s {
		t.Fatalf("expected playback to start after leading silence, cursor %d, player %s", a.position, p.at)
	}
	a.updatePlaybackPosition()
	p.at = 2999 * time.Millisecond
	if !a.updatePlaybackPosition() || a.position != 2_999_000 || len(p.seeks) != 1 {
		t.Fatalf("kept video should advance without a seek, cursor %d, seeks %v", a.position, p.seeks)
	}

	p.at, p.deferSeek = 3*time.Second, true
	if !a.updatePlaybackPosition() || a.position != 5*s || p.seeks[1] != 5*time.Second {
		t.Fatalf("expected a source seek from 3s to 5s, cursor %d, seeks %v", a.position, p.seeks)
	}
	if !a.updatePlaybackPosition() || a.position != 5*s || len(p.seeks) != 2 {
		t.Fatalf("pending native seek regressed or retried, cursor %d, seeks %v", a.position, p.seeks)
	}
	p.at, p.deferSeek = 5*time.Second, false
	a.updatePlaybackPosition()
	p.at = 5500 * time.Millisecond
	a.togglePlay()
	a.togglePlay()
	if !p.Playing() || a.position != 5_500_000 || len(p.seeks) != 2 {
		t.Fatalf("pause and resume should retain the source position, cursor %d, seeks %v", a.position, p.seeks)
	}
	p.at = 7015 * time.Millisecond
	if a.updatePlaybackPosition() || a.position != 7*s || p.Playing() || p.at != 7*time.Second {
		t.Fatalf("expected playback to stop before the removed tail, cursor %d, player %s", a.position, p.at)
	}
	p.deferSeek = true
	a.seek(2 * s)
	a.togglePlay()
	if !a.updatePlaybackPosition() || a.position != 2*s || len(p.seeks) != 4 {
		t.Fatalf("stale timestamp after seeking backwards, cursor %d, seeks %v", a.position, p.seeks)
	}
	p.at, p.deferSeek = 2*time.Second, false
	a.updatePlaybackPosition()
	p.at = 2100 * time.Millisecond
	if !a.updatePlaybackPosition() || a.position != 2_100_000 {
		t.Fatalf("playhead did not resume after seeking backwards, cursor %d", a.position)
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
	a.setPreviewMode(true)
	a.togglePlay()
	p.at = 3 * time.Second
	if !a.updatePlaybackPosition() || a.position != 3*s {
		t.Fatalf("original playback should play removed intervals, got %d", a.position)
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

type previewVideoSeeker struct {
	frame image.Image
	seeks []time.Duration
}

func (d *previewVideoSeeker) Next() (ui.VideoFrame, error) {
	return ui.VideoFrame{Image: d.frame, Duration: time.Second}, nil
}

func (d *previewVideoSeeker) Rewind() error { return nil }

func (d *previewVideoSeeker) Seek(at time.Duration) (time.Duration, error) {
	d.seeks = append(d.seeks, at)
	return at, nil
}

func TestVideoPreviewPreloadsNextRetainedClip(t *testing.T) {
	item := &asset{
		name: "口播.mp4", info: media.Info{Duration: 3 * timeline.Second, Video: true},
		history: timeline.History{Clips: []timeline.Clip{
			{Span: timeline.Span{End: timeline.Second}, Keep: true},
			{Span: timeline.Span{Start: timeline.Second, End: 2 * timeline.Second}},
			{Span: timeline.Span{Start: 2 * timeline.Second, End: 3 * timeline.Second}, Keep: true},
		}},
	}
	activeDecoder := &previewVideoSeeker{frame: image.NewRGBA(image.Rect(0, 0, 16, 16))}
	active, err := ui.NewVideoPlayer(activeDecoder)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	nextDecoder := &previewVideoSeeker{frame: image.NewRGBA(image.Rect(0, 0, 16, 16))}
	next, err := ui.NewVideoPlayer(nextDecoder)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	active.Pause()
	next.Pause()
	next.SetMuted(true)
	a := &app{assets: []*asset{item}, selected: item, opts: defaultFilterOptions(), previewState: previewState{
		player: active, video: active, videoPreloads: []videoPreload{{player: next}},
	}}
	view := ui.NewTester(a.view, 1180, 790)
	view.Frame()
	a.preloadVideoPreloads(500_000)
	if !slices.Equal(nextDecoder.seeks, []time.Duration{2 * time.Second}) || a.videoPreloads[0].target != 2*timeline.Second {
		t.Fatalf("next player was not preloaded at the retained clip: %v, %+v", nextDecoder.seeks, a.videoPreloads)
	}
	a.videoPreloads[0].phase = videoPreloadReady
	if !a.switchVideoPreview(2 * timeline.Second) {
		t.Fatal("preloaded player was not adopted at the cut")
	}
	if a.player != next || a.video != next || len(a.videoPreloads) != 1 || a.videoPreloads[0].player != active {
		t.Fatalf("unexpected player swap: player=%p video=%p preloads=%+v", a.player, a.video, a.videoPreloads)
	}
	if next.Muted() || !active.Muted() {
		t.Fatal("audio was not moved from the old player to the new one")
	}
}

func TestVideoPreviewQueuesMultipleUpcomingTargets(t *testing.T) {
	clips := []timeline.Clip{
		{Span: timeline.Span{End: timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: timeline.Second, End: 2 * timeline.Second}},
		{Span: timeline.Span{Start: 2 * timeline.Second, End: 3 * timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: 3 * timeline.Second, End: 4 * timeline.Second}},
		{Span: timeline.Span{Start: 4 * timeline.Second, End: 5 * timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: 5 * timeline.Second, End: 6 * timeline.Second}},
		{Span: timeline.Span{Start: 6 * timeline.Second, End: 7 * timeline.Second}, Keep: true},
	}
	got := upcomingVideoTargets(clips, 500_000, 2)
	if !slices.Equal(got, []int64{2 * timeline.Second, 4 * timeline.Second}) {
		t.Fatalf("upcoming targets = %v", got)
	}
}

func TestVideoPreloadStartsWhenSwitchingFromOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.mp4")
	if err := os.WriteFile(path, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	p, err := ui.NewVideoPlayer(&previewVideoSeeker{frame: image.NewRGBA(image.Rect(0, 0, 16, 16))})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.Pause()
	item := &asset{path: path, file: file, info: media.Info{Duration: 2 * timeline.Second, Video: true}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{End: timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: timeline.Second, End: 2 * timeline.Second}},
	}}}
	a := &app{selected: item, previewState: previewState{player: p, video: p, originalPreview: true}}
	a.setPreviewMode(false)
	a.workers.Wait()
	if !a.videoPreloadsStarted {
		t.Fatal("switching to filtered playback did not start preloading")
	}
}

func TestVideoPreviewPreservesLaterPreloadAfterColdCut(t *testing.T) {
	s := timeline.Second
	item := &asset{info: media.Info{Duration: 7 * s, Video: true}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{End: s}, Keep: true},
		{Span: timeline.Span{Start: s, End: 2 * s}},
		{Span: timeline.Span{Start: 2 * s, End: 3 * s}, Keep: true},
		{Span: timeline.Span{Start: 3 * s, End: 4 * s}},
		{Span: timeline.Span{Start: 4 * s, End: 5 * s}, Keep: true},
		{Span: timeline.Span{Start: 5 * s, End: 6 * s}},
		{Span: timeline.Span{Start: 6 * s, End: 7 * s}, Keep: true},
	}}}
	players := make([]*ui.VideoPlayer, 3)
	decoders := make([]*previewVideoSeeker, 3)
	for i := range players {
		decoders[i] = &previewVideoSeeker{frame: image.NewRGBA(image.Rect(0, 0, 16, 16))}
		var err error
		players[i], err = ui.NewVideoPlayer(decoders[i])
		if err != nil {
			t.Fatal(err)
		}
		defer players[i].Close()
	}
	a := &app{selected: item, previewState: previewState{player: players[0], video: players[0], videoPreloads: []videoPreload{
		{player: players[1], target: 2 * s, phase: videoPreloadPriming},
		{player: players[2], target: 4 * s, phase: videoPreloadReady},
	}}}
	// A cut whose first preload is still warming falls back to a native seek.
	players[0].Seek(time.Second)
	players[0].Play()
	a.position = s
	a.updatePlaybackPosition()
	if a.position != 2*s {
		t.Fatalf("cut was not skipped: position %d", a.position)
	}
	if a.videoPreloads[1].target != 4*s || a.videoPreloads[1].phase != videoPreloadReady {
		t.Fatalf("later preload was discarded: %+v", a.videoPreloads[1])
	}
	if a.videoPreloads[0].target != 6*s || !slices.Equal(decoders[1].seeks, []time.Duration{6 * time.Second}) {
		t.Fatalf("obsolete preload was not immediately reused: %+v, seeks %v", a.videoPreloads[0], decoders[1].seeks)
	}
}

func TestFilteredVideoAnticipatesCutBetweenUpdates(t *testing.T) {
	item := &asset{info: media.Info{Duration: 2 * timeline.Second, Video: true}, history: timeline.History{Clips: []timeline.Clip{
		{Span: timeline.Span{End: timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: timeline.Second, End: 1_005_000}},
		{Span: timeline.Span{Start: 1_005_000, End: 2 * timeline.Second}, Keep: true},
	}}}
	p := &testPreviewPlayer{at: 995 * time.Millisecond, playing: true}
	a := &app{selected: item, previewState: previewState{player: p}}
	if !a.updatePlaybackPosition() || len(p.seeks) != 1 || p.seeks[0] != 1005*time.Millisecond {
		t.Fatalf("expected a seek before the short cut passes between frames, got %v", p.seeks)
	}
}
