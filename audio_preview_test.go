package main

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

type sampleSource struct {
	samples []float32
	at      int
}

func TestAudioFormatWorkflow(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate audio fixtures")
	}
	for _, tc := range []struct{ extension, encoder string }{
		{"wav", "pcm_s16le"}, {"opus", "libopus"}, {"aiff", "pcm_s16be"},
		{"caf", "pcm_s16le"}, {"wma", "wmav2"}, {"ac3", "ac3"},
	} {
		t.Run(tc.extension, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "素材."+tc.extension)
			out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i",
				"aevalsrc='0.2*sin(2*PI*440*t)*(between(t,0.5,2)+between(t,5,7)+between(t,9,11))':s=48000:d=12",
				"-c:a", tc.encoder, source).CombinedOutput()
			if err != nil {
				t.Fatalf("fixture: %v\n%s", err, out)
			}
			ctx := context.Background()
			progress := func(float64) {}
			_, peaks, err := media.Waveform(ctx, source, progress)
			if err != nil {
				t.Fatal(err)
			}
			clips, err := media.Detect(ctx, source, timeline.Settings{Threshold: timeline.AutomaticThreshold(peaks)}, progress)
			if err != nil {
				t.Fatal(err)
			}
			kept := timeline.Kept(clips)
			if len(kept) != 3 {
				t.Fatalf("retained %v", kept)
			}
			for _, mode := range [][]timeline.Clip{nil, clips} {
				p, err := openAudioPreview(source, mode)
				if err != nil {
					t.Fatal(err)
				}
				p.Close()
			}
			original, err := media.OpenAudio(source)
			if err != nil {
				t.Fatal(err)
			}
			defer original.Close()
			assertLevel := func(d interface {
				Read([]float32) (int, error)
				SetPosition(int64) error
			}, frame int64, loud bool) {
				t.Helper()
				if err := d.SetPosition(frame); err != nil {
					t.Fatal(err)
				}
				buf := make([]float32, 4096)
				n, err := d.Read(buf)
				var peak float64
				for _, sample := range buf[:n] {
					peak = max(peak, math.Abs(float64(sample)))
				}
				if err != nil || n != len(buf) || loud && peak < .1 || !loud && peak > .01 {
					t.Fatalf("frame %d, loud=%t: peak %.3f, %d samples, error %v", frame, loud, peak, n, err)
				}
			}
			assertLevel(original, 48000, true)
			assertLevel(original, 3*48000, false)
			assertLevel(original, 10*48000, true)
			assertLevel(original, 48000, true)
			cut := newAuditionDecoder(original, nil, clips)
			boundary := cut.spans[2].editedStart
			assertLevel(cut, boundary+24000, true)
			rendered, err := media.Export(ctx, source, dir, "导出", kept, progress)
			if err != nil {
				t.Fatal(err)
			}
			info, _, err := media.Waveform(ctx, rendered, progress)
			// The exporter rounds cumulative time per retained interval, allowing one sample of drift.
			if err != nil || math.Abs(float64(info.Duration-cut.Len()*timeline.Second/48000)) > float64(len(kept))*22 {
				t.Fatalf("exported %d µs, preview %d samples, error %v", info.Duration, cut.Len(), err)
			}
		})
	}
}

func (s *sampleSource) SampleRate() int { return 1000 }
func (s *sampleSource) Channels() int   { return 1 }
func (s *sampleSource) Len() int64      { return int64(len(s.samples)) }
func (s *sampleSource) SetPosition(at int64) error {
	s.at = int(at)
	return nil
}
func (s *sampleSource) Read(buf []float32) (int, error) {
	n := copy(buf, s.samples[s.at:])
	s.at += n
	if s.at == len(s.samples) {
		return n, io.EOF
	}
	return n, nil
}

type longSampleSource struct{ sampleSource }

func (*longSampleSource) SampleRate() int { return 192000 }
func (*longSampleSource) Len() int64      { return -1 }

func TestAuditionLongSourceSamplePositions(t *testing.T) {
	start := int64(14*60*60)*timeline.Second + 500000
	end := start + timeline.Second
	d := newAuditionDecoder(&longSampleSource{}, nil, []timeline.Clip{{Span: timeline.Span{Start: start, End: end}, Keep: true}})
	if len(d.spans) != 1 || d.spans[0].sourceStart != (14*60*60*192000+96000) || d.Len() != 192000 {
		t.Fatalf("incorrect long source positions: %+v, length %d", d.spans, d.Len())
	}
}

func TestAuditionReadsOnlyRetainedSamples(t *testing.T) {
	// The loud samples stand in for a manually removed sound, including at both ends.
	src := &sampleSource{samples: []float32{1, .1, .2, 1, 1, .3, .4, 1}}
	clips := []timeline.Clip{
		{Span: timeline.Span{Start: 1000, End: 3000}, Keep: true},
		{Span: timeline.Span{Start: 5000, End: 7000}, Keep: true},
	}
	d := newAuditionDecoder(src, nil, clips)
	buf := make([]float32, 10)
	n, err := d.Read(buf)
	if err != nil || d.Len() != 4 || !slices.Equal(buf[:n], []float32{.1, .2, .3, .4}) {
		t.Fatalf("rendered samples = %v, length %d, error %v", buf[:n], d.Len(), err)
	}
	if n, err = d.Read(buf); n != 0 || err != io.EOF {
		t.Fatalf("read after retained end returned %d, %v", n, err)
	}
	if err := d.SetPosition(2); err != nil {
		t.Fatal(err)
	}
	n, err = d.Read(buf)
	if err != nil || !slices.Equal(buf[:n], []float32{.3, .4}) {
		t.Fatalf("seek across removed region = %v, error %v", buf[:n], err)
	}
}

func TestPreviewDownmixesCenterChannel(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate a surround fixture")
	}
	source := filepath.Join(t.TempDir(), "center.flac")
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i",
		"aevalsrc='0|0|0.4*sin(2*PI*440*t)|0|0|0':s=48000:d=1:c=5.1", source).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	decoder, err := media.OpenAudio(source)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	if decoder.Channels() != 2 {
		t.Fatalf("preview has %d channels", decoder.Channels())
	}
	var pcm [2048]float32
	n, err := decoder.Read(pcm[:])
	if err != nil || n != len(pcm) {
		t.Fatalf("read %d samples: %v", n, err)
	}
	var left, right float32
	for i := 0; i < n; i += 2 {
		left, right = max(left, pcm[i]), max(right, pcm[i+1])
	}
	if left < .1 || right < .1 {
		t.Fatalf("center channel lost in stereo: left %.3f right %.3f", left, right)
	}
}

func TestPreviewReadsEveryResampledSample(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate a surround fixture")
	}
	source := filepath.Join(t.TempDir(), "tail.flac")
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i",
		"aevalsrc=0.2*sin(2*PI*440*t)*gte(t\\,0.9):s=48000:d=1,pan=5.1|c0=c0|c1=c0|c2=c0|c3=c0|c4=c0|c5=c0",
		source).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	decoder, err := media.OpenAudio(source)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	pcm := readAllAudio(t, decoder)
	reference := referenceAudio(t, ffmpeg, source, decoder.SampleRate(), decoder.Channels())
	if got, want := len(pcm), len(reference); got != want {
		t.Fatalf("decoded %d float samples, ffmpeg reference has %d", got, want)
	}
	appRMS := audioRMS(pcm, decoder.SampleRate(), decoder.Channels(), .9, .1)
	referenceRMS := audioRMS(reference, decoder.SampleRate(), decoder.Channels(), .9, .1)
	if appRMS < .05 || math.Abs(appRMS-referenceRMS) > referenceRMS*.1 {
		t.Fatalf("tail RMS %.4f, ffmpeg reference %.4f", appRMS, referenceRMS)
	}
}

func TestPreviewReadsDynamicRateSwitch(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate a dynamic-rate fixture")
	}
	dir := t.TempDir()
	first := filepath.Join(dir, "first.ts")
	second := filepath.Join(dir, "second.ts")
	source := filepath.Join(dir, "switch.ts")
	for _, part := range []struct {
		path, audio string
		offset      string
	}{
		{first, "sine=frequency=440:sample_rate=44100:duration=1", ""},
		{second, "sine=frequency=660:sample_rate=48000:duration=1", "1.02"},
	} {
		args := []string{"-v", "error", "-f", "lavfi", "-i", part.audio}
		if part.offset != "" {
			args = append(args, "-output_ts_offset", part.offset)
		}
		args = append(args, "-c:a", "ac3", "-b:a", "128k", "-f", "mpegts", part.path)
		out, err := exec.Command(ffmpeg, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture: %v\n%s", err, out)
		}
	}
	firstData, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	secondData, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, append(firstData, secondData...), 0600); err != nil {
		t.Fatal(err)
	}
	info, peaks, err := media.Waveform(context.Background(), source, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	wantBins := (int64(math.Round(float64(info.Duration)*float64(info.Rate)/float64(timeline.Second))) +
		timeline.PeakSamples - 1) / timeline.PeakSamples
	if int64(len(peaks)) != wantBins {
		t.Fatalf("waveform has %d bins, want %d", len(peaks), wantBins)
	}
	decoder, err := media.OpenAudio(source)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	pcm := readAllAudio(t, decoder)
	reference := referenceAudio(t, ffmpeg, source, decoder.SampleRate(), decoder.Channels())
	appFrames := int64(len(pcm) / decoder.Channels())
	referenceFrames := int64(len(reference) / decoder.Channels())
	if difference := max(appFrames, referenceFrames) - min(appFrames, referenceFrames); difference > int64(decoder.SampleRate()/30) {
		t.Fatalf("decoded %d frames at %d Hz, ffmpeg reference has %d",
			appFrames, decoder.SampleRate(), referenceFrames)
	}
	for _, segment := range []struct {
		name               string
		start, duration    float64
		frequency, otherHz float64
	}{
		{"first rate", .35, .25, 440, 660},
		{"second rate", 1.35, .25, 660, 440},
		{"second rate tail", 1.9, .1, 660, 440},
		{"final samples", 1.98, .02, 660, 440},
	} {
		t.Run(segment.name, func(t *testing.T) {
			appContrast := toneContrast(pcm, decoder.SampleRate(), decoder.Channels(),
				segment.start, segment.duration, segment.frequency, segment.otherHz)
			referenceContrast := toneContrast(reference, decoder.SampleRate(), decoder.Channels(),
				segment.start, segment.duration, segment.frequency, segment.otherHz)
			if appContrast < 20 || referenceContrast < 20 {
				t.Fatalf("tone contrast %.1f, ffmpeg reference %.1f", appContrast, referenceContrast)
			}
			appRMS := audioRMS(pcm, decoder.SampleRate(), decoder.Channels(), segment.start, segment.duration)
			referenceRMS := audioRMS(reference, decoder.SampleRate(), decoder.Channels(), segment.start, segment.duration)
			if math.Abs(appRMS-referenceRMS) > referenceRMS*.1 {
				t.Fatalf("RMS %.4f, ffmpeg reference %.4f", appRMS, referenceRMS)
			}
		})
	}
}

func readAllAudio(t *testing.T, decoder *media.AudioDecoder) []float32 {
	t.Helper()
	var result []float32
	buf := make([]float32, 4096)
	for {
		n, err := decoder.Read(buf)
		result = append(result, buf[:n]...)
		if err == io.EOF {
			return result
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func referenceAudio(t *testing.T, ffmpeg, source string, rate, channels int) []float32 {
	t.Helper()
	out, err := exec.Command(ffmpeg, "-v", "error", "-i", source, "-map", "0:a:0",
		"-ac", strconv.Itoa(channels), "-ar", strconv.Itoa(rate), "-f", "f32le", "-").Output()
	if err != nil {
		t.Fatalf("ffmpeg reference decode: %v", err)
	}
	if len(out)%4 != 0 {
		t.Fatalf("ffmpeg reference returned %d bytes", len(out))
	}
	pcm := make([]float32, len(out)/4)
	for i := range pcm {
		pcm[i] = math.Float32frombits(binary.LittleEndian.Uint32(out[i*4:]))
	}
	return pcm
}

func audioRMS(pcm []float32, rate, channels int, start, duration float64) float64 {
	from := max(0, min(len(pcm)/channels, int(math.Round(start*float64(rate)))))
	to := max(from, min(len(pcm)/channels, int(math.Round((start+duration)*float64(rate)))))
	var energy float64
	for _, sample := range pcm[from*channels : to*channels] {
		energy += float64(sample) * float64(sample)
	}
	if to == from {
		return 0
	}
	return math.Sqrt(energy / float64((to-from)*channels))
}

func toneContrast(pcm []float32, rate, channels int, start, duration, frequency, other float64) float64 {
	return tonePower(pcm, rate, channels, start, duration, frequency) /
		max(1e-12, tonePower(pcm, rate, channels, start, duration, other))
}

func tonePower(pcm []float32, rate, channels int, start, duration, frequency float64) float64 {
	from := max(0, min(len(pcm)/channels, int(math.Round(start*float64(rate)))))
	to := max(from, min(len(pcm)/channels, int(math.Round((start+duration)*float64(rate)))))
	var real, imaginary float64
	for frame := from; frame < to; frame++ {
		phase := 2 * math.Pi * frequency * float64(frame-from) / float64(rate)
		for channel := 0; channel < channels; channel++ {
			sample := float64(pcm[frame*channels+channel])
			real += sample * math.Cos(phase)
			imaginary -= sample * math.Sin(phase)
		}
	}
	return real*real + imaginary*imaginary
}

func TestAudioDecoderHonorsCanceledContext(t *testing.T) {
	source := selectionExportFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if decoder, err := media.OpenAudioContext(ctx, source); err != context.Canceled || decoder != nil {
		t.Fatalf("open canceled audio = %v, %v", decoder, err)
	}
}

func TestOpenPreviewMatchesPreviewMode(t *testing.T) {
	source := selectionExportFixture(t)
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	clips := []timeline.Clip{
		{Span: timeline.Span{Start: 0, End: timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: timeline.Second, End: 2 * timeline.Second}, Keep: false},
	}
	item := &asset{
		path:    source,
		file:    file,
		info:    media.Info{Duration: 2 * timeline.Second, Rate: 48000, Channels: 1},
		history: timeline.History{Clips: clips},
	}

	a := &app{selected: item}
	a.openPreview(item)
	a.workers.Wait()
	if a.player == nil {
		t.Fatalf("expected preview player, got error %q", a.previewIssue)
	}
	if _, ok := a.player.(*auditionPlayer); !ok {
		a.closePreview()
		t.Fatalf("filtered mode should open auditionPlayer directly, got %T", a.player)
	}
	if !a.prepareAudioPlayback(clips) {
		a.closePreview()
		t.Fatal("prepareAudioPlayback failed")
	}
	a.closePreview()

	a.originalPreview = true
	a.openPreview(item)
	a.workers.Wait()
	if a.player == nil {
		t.Fatalf("expected original preview player, got error %q", a.previewIssue)
	}
	if _, ok := a.player.(*audioPreview); !ok {
		a.closePreview()
		t.Fatalf("original mode should open audioPreview directly, got %T", a.player)
	}
	a.closePreview()
}

func TestPreviewModeSwitchRejectsStaleLoad(t *testing.T) {
	source := selectionExportFixture(t)
	item := &asset{path: source, name: filepath.Base(source)}
	if err := item.filter(t.Context(), defaultFilterOptions(), func(float64) {}, nil); err != nil {
		t.Fatal(err)
	}
	clips := []timeline.Clip{
		{Span: timeline.Span{End: timeline.Second}, Keep: true},
		{Span: timeline.Span{Start: timeline.Second, End: 2 * timeline.Second}, Keep: false},
	}
	item.history = timeline.History{Clips: clips}
	item.filtered = clips
	a := &app{assets: []*asset{item}, selected: item, opts: defaultFilterOptions()}
	t.Cleanup(a.closePreview)
	a.openPreview(item)
	a.workers.Wait()
	if _, ok := a.player.(*auditionPlayer); !ok {
		t.Fatalf("initial filtered preview = %T, issue %q", a.player, a.previewIssue)
	}

	previousOpen := openPreviewAudio
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	defer func() {
		openPreviewAudio = previousOpen
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	openPreviewAudio = func(ctx context.Context, path string, clips []timeline.Clip, audio media.AudioChoice) (player, error) {
		if clips == nil {
			started <- struct{}{}
			<-release
			return &testPreviewPlayer{at: time.Second}, nil
		}
		return previousOpen(ctx, path, clips, audio)
	}

	a.position = 500_000
	a.setPreviewMode(true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("original preview did not start")
	}
	a.setPreviewMode(false)
	close(release)
	a.workers.Wait()
	if a.originalPreview {
		t.Fatal("mode did not return to filtered")
	}
	p, ok := a.player.(*auditionPlayer)
	if !ok {
		t.Fatalf("stale original player was adopted: %T, issue %q", a.player, a.previewIssue)
	}
	if !slices.Equal(p.clips, clips) || len(p.spans) != 1 || p.spans[0].sourceEnd != 48000 {
		t.Fatalf("filtered player spans = %+v, clips = %+v", p.spans, p.clips)
	}
	p.Seek(1500 * time.Millisecond)
	if position := p.Position().Microseconds(); position > timeline.Second {
		t.Fatalf("playback crossed the removed interval to %d", position)
	}
}

func TestPreviewRejectsChangedSourceAndOffersRetry(t *testing.T) {
	for _, name := range []string{"initial open", "mode switch", "play with existing preview"} {
		t.Run(name, func(t *testing.T) {
			path := selectionExportFixture(t)
			item := &asset{path: path, name: filepath.Base(path)}
			opts := defaultFilterOptions()
			if err := item.filter(context.Background(), opts, func(float64) {}, nil); err != nil {
				t.Fatal(err)
			}
			a := &app{assets: []*asset{item}, selected: item, opts: opts}
			t.Cleanup(a.closePreview)
			if name != "initial open" {
				a.openPreview(item)
				a.workers.Wait()
				if a.player == nil {
					t.Fatalf("cannot open preview: %s", a.previewIssue)
				}
			}
			newer := item.file.ModTime().Add(time.Hour)
			if err := os.Chtimes(path, newer, newer); err != nil {
				t.Fatal(err)
			}
			if name == "initial open" {
				a.openPreview(item)
			} else {
				if name == "mode switch" {
					a.setPreviewMode(true)
				}
				a.togglePlay()
			}
			a.workers.Wait()
			if a.player != nil || a.previewIssue != "素材已改变，请先重新过滤" {
				t.Fatalf("expected changed source error, got player %T and issue %q", a.player, a.previewIssue)
			}
			if _, ok := ui.NewTester(a.view, 930, 690).Find("重试预览"); !ok {
				t.Fatal("missing retry action")
			}
		})
	}
}
