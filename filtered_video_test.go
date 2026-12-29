package main

import (
	"context"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func TestFilteredVideoDropsFramesFromOldSeek(t *testing.T) {
	v := &filteredVideo{frames: make(chan filteredVideoFrame, 4), seeks: make(chan filteredVideoSeek, 1), sequence: 1}
	frame := image.NewRGBA(image.Rect(0, 0, 2, 2))
	v.frames <- filteredVideoFrame{position: 1, image: frame, sequence: 1}
	v.seek(100)
	if v.update(100) || v.ready {
		t.Fatal("accepted a frame from the previous seek")
	}
	v.frames <- filteredVideoFrame{position: 100, image: frame, sequence: 2}
	if !v.update(100) || !v.ready {
		t.Fatal("did not display the current seek")
	}
}

func TestFilteredVideoBufferingCanBeStopped(t *testing.T) {
	item := &asset{info: media.Info{Duration: 2 * timeline.Second, Video: true}, history: timeline.History{Clips: []timeline.Clip{{Span: timeline.Span{End: 2 * timeline.Second}, Keep: true}}}}
	p := &testPreviewPlayer{}
	v := &filteredVideo{frames: make(chan filteredVideoFrame, 1), seeks: make(chan filteredVideoSeek, 1)}
	a := &app{selected: item, previewState: previewState{player: p, filteredVideo: v}}
	a.togglePlay()
	if !a.filteredResume || p.Playing() {
		t.Fatal("play did not wait for the target frame")
	}
	a.stopPreviewAndRewind()
	if a.filteredResume || p.Playing() {
		t.Fatal("stop did not cancel buffered playback")
	}
}

func TestFilteredVideoResumesWithoutRepeatingAudioRoundingSeek(t *testing.T) {
	source, err := filepath.Abs(filepath.Join("scripts", "fixtures", "smoke.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	info, _, err := media.WaveformChoice(t.Context(), source, func(float64) {}, media.AudioChoiceFor(media.Info{}))
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	clips := []timeline.Clip{{Span: timeline.Span{End: info.Duration}, Keep: true}}
	p, err := openAudioPreviewContext(t.Context(), source, clips, media.AudioChoiceFor(info))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	// 48 kHz rounds this source position to a different microsecond value.
	position := int64(485_011)
	p.Seek(time.Duration(position) * time.Microsecond)
	if p.Position().Microseconds() == position {
		t.Fatal("fixture position does not exercise audio sample rounding")
	}
	item := &asset{path: source, file: file, info: info, history: timeline.History{Clips: clips}}
	v := startFilteredVideo(t.Context(), source, file, media.AudioChoiceFor(info), position, clips)
	defer v.close()
	deadline := time.Now().Add(5 * time.Second)
	for !v.ready && time.Now().Before(deadline) {
		select {
		case err := <-v.errors:
			t.Fatal(err)
		default:
		}
		v.update(position)
		time.Sleep(time.Millisecond)
	}
	if !v.ready {
		t.Fatal("preview did not become ready")
	}

	a := &app{selected: item, opts: defaultFilterOptions(), previewState: previewState{player: p, filteredVideo: v}}
	a.position = position
	a.togglePlay()
	if !p.Playing() || !v.ready {
		t.Fatal("play restarted the filtered video seek")
	}
}

func TestFilteredVideoDecodesAndCancels(t *testing.T) {
	path := filepath.Join("scripts", "fixtures", "smoke.mp4")
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	clips := []timeline.Clip{{Span: timeline.Span{End: 10 * timeline.Second}, Keep: true}}
	v := startFilteredVideo(context.Background(), path, file, media.AudioChoice{Track: -1}, 0, clips)
	defer v.close()
	deadline := time.Now().Add(5 * time.Second)
	for !v.ready && time.Now().Before(deadline) {
		select {
		case err := <-v.errors:
			t.Fatal(err)
		default:
		}
		v.update(0)
		time.Sleep(time.Millisecond)
	}
	if !v.ready {
		t.Fatal("no preview frame")
	}
	v.seek(500_000)
	deadline = time.Now().Add(5 * time.Second)
	for !v.ready && time.Now().Before(deadline) {
		select {
		case err := <-v.errors:
			t.Fatal(err)
		default:
		}
		v.update(500_000)
		time.Sleep(time.Millisecond)
	}
	if !v.ready {
		t.Fatal("seek did not produce a preview frame")
	}
	// Rapid seeks must discard old frames, including at the end of the file.
	v.seek(0)
	v.seek(10 * timeline.Second)
	deadline = time.Now().Add(5 * time.Second)
	for !v.ready && time.Now().Before(deadline) {
		select {
		case err := <-v.errors:
			t.Fatal(err)
		default:
		}
		v.update(10 * timeline.Second)
		time.Sleep(time.Millisecond)
	}
	if !v.ready {
		t.Fatal("final seek did not produce a preview frame")
	}
	v.close()
	select {
	case <-v.done:
	case <-time.After(5 * time.Second):
		t.Fatal("decoder did not stop")
	}
}

func TestFilteredVideoSkipsLongRemovedRange(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg creates the video fixture")
	}
	path := filepath.Join(t.TempDir(), "long-gap.mp4")
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x90:r=10:d=12", "-f", "lavfi", "-i", "sine=d=12", "-c:v", "libx264", "-g", "10", "-c:a", "aac", "-shortest", path).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s := timeline.Second
	clips := []timeline.Clip{
		{Span: timeline.Span{End: s}, Keep: true},
		{Span: timeline.Span{Start: s, End: 9 * s}},
		{Span: timeline.Span{Start: 9 * s, End: 12 * s}, Keep: true},
	}
	v := startFilteredVideo(t.Context(), path, file, media.AudioChoice{Track: -1}, 0, clips)
	defer v.close()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case frame := <-v.frames:
			if frame.position >= 9*s {
				return
			}
			if frame.position >= s {
				t.Fatalf("retained a removed frame at %d", frame.position)
			}
		case err := <-v.errors:
			t.Fatal(err)
		case <-deadline:
			t.Fatal("did not reach the next retained range")
		}
	}
}

func TestFilteredVideoLongPlayback(t *testing.T) {
	path := os.Getenv("SILENCECUT_TEST_PREVIEW_VIDEO")
	if path == "" {
		t.Skip("set SILENCECUT_TEST_PREVIEW_VIDEO")
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := defaultFilterOptions().settings(0)
	if err != nil {
		t.Fatal(err)
	}
	analysis, err := media.AnalyzeAudio(t.Context(), path, settings, func(float64) {}, nil)
	if err != nil {
		t.Fatal(err)
	}
	at, ok := nextRetained(analysis.Clips, analysis.Info.Duration*4/5)
	if !ok {
		t.Fatal("no retained clip")
	}
	p, err := openAudioPreviewContext(t.Context(), path, analysis.Clips, media.AudioChoiceFor(analysis.Info))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	item := &asset{path: path, file: file, info: analysis.Info, history: timeline.History{Clips: analysis.Clips}}
	v := startFilteredVideo(t.Context(), path, file, media.AudioChoiceFor(analysis.Info), at, analysis.Clips)
	defer v.close()
	a := &app{selected: item, assets: []*asset{item}, opts: defaultFilterOptions(), previewState: previewState{player: p, filteredVideo: v}}
	a.position = at
	view := ui.NewTester(a.view, 1180, 790)
	p.Seek(time.Duration(at) * time.Microsecond)
	deadline := time.Now().Add(10 * time.Second)
	for !v.ready && time.Now().Before(deadline) {
		select {
		case err := <-v.errors:
			t.Fatal(err)
		default:
		}
		v.update(at)
		time.Sleep(5 * time.Millisecond)
	}
	if !v.ready {
		t.Fatal("preview did not become ready")
	}
	a.previewChanged()
	view.Frame()
	p.Play()
	start := time.Now()
	previousFrame := v.displayed
	frames := 0
	var maxLag int64
	for time.Since(start) < 8*time.Second {
		a.previewTickOnce()
		view.Frame()
		if v.displayed != previousFrame {
			frames++
			previousFrame = v.displayed
		}
		var lag int64
		for i := clipAt(analysis.Clips, v.displayed); i < len(analysis.Clips) && analysis.Clips[i].Start < a.position; i++ {
			clip := analysis.Clips[i]
			if clip.Keep {
				lag += max(0, min(clip.End, a.position)-max(clip.Start, v.displayed))
			}
		}
		maxLag = max(maxLag, lag)
		time.Sleep(16 * time.Millisecond)
	}
	t.Logf("source %.3fs -> %.3fs in %s; playing=%t frames=%d max-video-lag=%s", float64(at)/1e6, float64(a.position)/1e6, time.Since(start), p.Playing(), frames, time.Duration(maxLag)*time.Microsecond)
	if a.position <= at+2*timeline.Second {
		t.Fatal("playback did not advance")
	}
	if frames < 60 || maxLag > 500_000 {
		t.Fatalf("video failed to keep up: frames=%d lag=%s", frames, time.Duration(maxLag)*time.Microsecond)
	}
}

func TestPreviewRecyclesOnlyReplacedFrames(t *testing.T) {
	v := &filteredVideo{frames: make(chan filteredVideoFrame, 3), recycled: make(chan *image.RGBA, 3)}
	first, skipped, current := image.NewRGBA(image.Rect(0, 0, 2, 2)), image.NewRGBA(image.Rect(0, 0, 2, 2)), image.NewRGBA(image.Rect(0, 0, 2, 2))
	v.frames <- filteredVideoFrame{image: first}
	v.update(0)
	if len(v.recycled) != 0 {
		t.Fatal("recycled visible pixels")
	}
	v.frames <- filteredVideoFrame{position: 1, image: skipped}
	v.frames <- filteredVideoFrame{position: 2, image: current}
	v.update(2)
	if len(v.recycled) != 2 || <-v.recycled != skipped || <-v.recycled != first || v.current != current {
		t.Fatal("unexpected frame ownership")
	}
}

func TestFilteredVideoEndSeekMakesProgress(t *testing.T) {
	path := filepath.Join("scripts", "fixtures", "smoke.mp4")
	decoder, err := media.OpenVideoPreview(t.Context(), path, media.AudioChoice{Track: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	end := int64(10 * timeline.Second)
	request := filteredVideoSeek{}
	if !request.shouldSkip(0, end) {
		t.Fatal("expected long skip")
	}
	request.position = end
	if err := decoder.SeekTime(end); err != nil {
		t.Fatal(err)
	}
	pts, img, err := decoder.NextPreview(end, nil, func(int64) bool { return false })
	if err != nil || img != nil || pts >= end-5*timeline.Second || request.shouldSkip(pts, end) {
		t.Fatalf("repeated seek at %d: %v", pts, err)
	}
}
