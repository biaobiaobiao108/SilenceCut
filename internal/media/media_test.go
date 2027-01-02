package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"silencecut/internal/timeline"
)

func discardProgress(float64) {}

func TestVideoPreviewDecoderSeeksAndDecodes(t *testing.T) {
	source := filepath.Join("..", "..", "scripts", "fixtures", "smoke.mp4")
	d, err := OpenVideoPreview(t.Context(), source, AudioChoice{Track: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.SeekTime(500_000); err != nil {
		t.Fatal(err)
	}
	var previous int64 = -1
	for i := 0; i < 3; i++ {
		pts, img, err := d.Next()
		if err != nil {
			t.Fatal(err)
		}
		if pts < previous || img.Bounds().Empty() {
			t.Fatalf("invalid video frame at %d", pts)
		}
		previous = pts
	}
}

func TestVideoPreviewHonorsRotation(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is required to create the video")
	}
	dir := t.TempDir()
	base, source := filepath.Join(dir, "base.mp4"), filepath.Join(dir, "rotated.mp4")
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=80x40:r=10:d=1", "-f", "lavfi", "-i", "sine=d=1", "-c:v", "libx264", "-c:a", "aac", "-shortest", base).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	out, err = exec.Command(ffmpeg, "-v", "error", "-display_rotation", "90", "-i", base, "-c", "copy", source).CombinedOutput()
	if err != nil {
		t.Fatalf("rotation: %v %s", err, out)
	}
	expected, err := exec.Command(ffmpeg, "-v", "error", "-i", source, "-frames:v", "1", "-pix_fmt", "rgba", "-f", "rawvideo", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	d, err := OpenVideoPreview(t.Context(), source, AudioChoice{Track: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, picture, err := d.Next()
	if err != nil {
		t.Fatal(err)
	}
	if picture.Bounds().Dx() != 40 || picture.Bounds().Dy() != 80 {
		t.Fatalf("rotated size: %v", picture.Bounds())
	}
	var total int
	for i := range expected {
		total += int(math.Abs(float64(int(expected[i]) - int(picture.Pix[i]))))
	}
	if float64(total)/float64(len(expected)) > 5 {
		t.Fatalf("rotated frame differs from ffmpeg: mean error %.2f", float64(total)/float64(len(expected)))
	}
}

func BenchmarkVideoPreviewDecoder(b *testing.B) {
	path := os.Getenv("SILENCECUT_TEST_VIDEO")
	if path == "" {
		b.Skip("set SILENCECUT_TEST_VIDEO to a video file")
	}
	d, err := OpenVideoPreview(b.Context(), path, AudioChoice{Track: -1})
	if err != nil {
		b.Fatal(err)
	}
	defer d.Close()
	at, err := strconv.ParseInt(os.Getenv("SILENCECUT_PREVIEW_SEEK_SECONDS"), 10, 64)
	if err != nil && os.Getenv("SILENCECUT_PREVIEW_SEEK_SECONDS") != "" {
		b.Fatal(err)
	}
	if at < 0 || at > math.MaxInt64/timeline.Second {
		b.Fatal("invalid preview seek")
	}
	if err := d.SeekTime(at * timeline.Second); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		_, _, err := d.Next()
		if err != nil {
			b.Fatal(err)
		}
	}
	if d.hardware {
		b.ReportMetric(1, "hardware")
	} else {
		b.ReportMetric(0, "hardware")
	}
}

func TestExportRetryPolicy(t *testing.T) {
	const (
		softwareMode        = int32(1)
		hardwareEncoderMode = int32(2)
		hardwareMode        = int32(3)
		directMode          = int32(4)
	)
	decodeErr := videoPipelineError{errors.New("decode"), true}
	encodeErr := videoPipelineError{errors.New("encode"), false}
	plainErr := errors.New("write")
	tests := []struct {
		name       string
		err        error
		info       Info
		mode       int32
		skipGaps   bool
		wantMode   int32
		wantSkip   bool
		wantFailed bool
	}{
		{"disable indexed seeks", errGapSeek, Info{Video: true}, directMode, true, directMode, false, false},
		{"repeat seek failure", errGapSeek, Info{Video: true}, directMode, false, directMode, false, true},
		{"decode fallback", decodeErr, Info{Video: true}, directMode, true, hardwareEncoderMode, true, false},
		{"encoder fallback", encodeErr, Info{Video: true}, directMode, true, hardwareMode, true, false},
		{"software encoder fallback", encodeErr, Info{Video: true}, hardwareEncoderMode, true, softwareMode, true, false},
		{"software encoder failure", encodeErr, Info{Video: true}, softwareMode, true, softwareMode, true, true},
		{"audio failure", plainErr, Info{}, softwareMode, true, softwareMode, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mode, skip, err := nextExportMode(tt.err, tt.info, tt.mode, tt.skipGaps)
			if mode != tt.wantMode || skip != tt.wantSkip || (err != nil) != tt.wantFailed {
				t.Fatalf("got mode=%d skip=%t err=%v, want mode=%d skip=%t failed=%t",
					mode, skip, err, tt.wantMode, tt.wantSkip, tt.wantFailed)
			}
		})
	}
}

func TestExportSourceIdentityRejectsReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.wav")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	identity, err := newSourceIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.verify(path); err != nil {
		t.Fatal(err)
	}
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if err := identity.verify(path); err == nil {
		t.Fatal("replacement source was accepted after a retry")
	}
	if _, err := ExportChoiceChecked(t.Context(), path, filepath.Dir(path), "output", []timeline.Span{{End: timeline.Second}}, discardProgress, defaultAudioChoice, identity.file); err == nil || !strings.Contains(err.Error(), "素材在读取期间已改变") {
		t.Fatalf("export accepted a source replaced after editing: %v", err)
	}
}

func TestExportRetryRequiresMatchingMediaClock(t *testing.T) {
	base := Info{Duration: 2 * timeline.Second, Rate: 48000, Channels: 2, Video: true, Width: 1920, Height: 1080}
	retry := base
	retry.hardwareDecoder = !base.hardwareDecoder
	if !sameMediaClock(base, retry) {
		t.Fatal("hardware decoder selection changed the media clock")
	}
	retry.Channels = 1
	if sameMediaClock(base, retry) {
		t.Fatal("channel change was accepted on retry")
	}
}

func TestAppendPeaksRejectsUnboundedAllocation(t *testing.T) {
	pcm := make([]float32, timeline.PeakSamples)
	if _, err := appendPeaks(nil, int64(maxWaveformBins)*timeline.PeakSamples, pcm, 1); err == nil {
		t.Fatal("oversized waveform allocation was accepted")
	}
	if _, err := appendPeaks(nil, maxInt64-1, pcm, 1); err == nil {
		t.Fatal("overflowing waveform timestamp was accepted")
	}
	if _, err := appendPeaks(nil, 0, pcm, 0); err == nil {
		t.Fatal("invalid channel count was accepted")
	}
}

func TestAppendPeaksMatchesPerSampleConversion(t *testing.T) {
	pcm := make([]float32, 60_000)
	for i := range pcm {
		pcm[i] = float32(math.Sin(float64(i)*.37)) * (1.4 + .3*float32(i%11))
	}
	start := int64(timeline.PeakSamples - 17)
	got, err := appendPeaks(nil, start, pcm, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := referencePeaks(nil, start, pcm, 2)
	if !slices.Equal(got, want) {
		t.Fatal("block peak conversion changed waveform samples")
	}
}

func referencePeaks(peaks []timeline.Peak, start int64, pcm []float32, channels int) []timeline.Peak {
	const width = timeline.PeakSamples
	end := start + int64(len(pcm)/channels)
	needed := (end-1)/width + 1 - int64(len(peaks))
	if needed > 0 {
		peaks = append(peaks, make([]timeline.Peak, int(needed))...)
	}
	for len(pcm) != 0 {
		count := min(len(pcm), int(width-start%width)*channels)
		peak := &peaks[start/width]
		for _, sample := range pcm[:count] {
			value := int16(max(-32768, min(32767, float64(sample)*32768)))
			peak.Min = min(peak.Min, value)
			peak.Max = max(peak.Max, value)
		}
		start += int64(count / channels)
		pcm = pcm[count:]
	}
	return peaks
}

func BenchmarkAppendPeaks(b *testing.B) {
	pcm := make([]float32, 10*48000*2)
	for i := range pcm {
		pcm[i] = float32(math.Sin(float64(i)*.013)) * .8
	}
	b.SetBytes(int64(len(pcm) * 4))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := appendPeaks(nil, 0, pcm, 2); err != nil {
			b.Fatal(err)
		}
	}
}

func TestAudioFrameWindowHandlesIrregularTimestamps(t *testing.T) {
	tests := []struct {
		name                  string
		start, samples, until int64
		wantStart, wantEnd    int64
		visible               bool
	}{
		{"negative preroll", -4800, 1024, 0, 0, 0, false},
		{"duplicate timestamp", 0, 1024, 1024, 0, 0, false},
		{"backward timestamp", 4096, 1024, 8192, 0, 0, false},
		{"starts after media end", 48000, 1024, 47000, 0, 0, false},
		{"partial overlap", 512, 2048, 1024, 1024, 2560, true},
		{"forward discontinuity", 20000, 1024, 1024, 20000, 21024, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end, visible := audioFrameWindow(tt.start, tt.samples, tt.until, 48000)
			if start != tt.wantStart || end != tt.wantEnd || visible != tt.visible {
				t.Fatalf("got [%d,%d) visible=%t, want [%d,%d) visible=%t",
					start, end, visible, tt.wantStart, tt.wantEnd, tt.visible)
			}
		})
	}
}

func TestAudioDecoderRestartRejectsDifferentSource(t *testing.T) {
	first := stereoFixture(t, 12000, 0, func(v int16) int16 { return v })
	decoder, err := OpenAudio(first)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	if err := decoder.restart(); err != nil {
		t.Fatalf("restarting the same source: %v", err)
	}
	second := stereoFixture(t, 12000, 100, func(v int16) int16 { return -v })
	decoder.path = second
	if err := decoder.restart(); err == nil {
		t.Fatal("restart accepted a different source with the same media clock")
	}
}

func TestAudioTrackSelectionIsSharedByWaveformPreviewAndExport(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate a multi-track fixture")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe is used to verify the exported audio track")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "multi-track.mkv")
	out, err := exec.Command(ffmpeg, "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=22050:cl=mono",
		"-f", "lavfi", "-i", "sine=frequency=880:sample_rate=48000:duration=2",
		"-t", "2", "-map", "0:a:0", "-map", "1:a:0", "-c:a", "flac",
		"-disposition:a:0", "0", "-disposition:a:1", "default", source).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	info, peaks, err := WaveformChoice(t.Context(), source, discardProgress, AudioChoiceFor(Info{}))
	if err != nil {
		t.Fatal(err)
	}
	if info.Rate != 48000 || info.AudioTrack == 0 || !info.AudioDefault {
		t.Fatalf("default track was not selected: %+v", info)
	}
	var peak int
	for _, value := range peaks {
		peak = max(peak, max(-int(value.Min), int(value.Max)))
	}
	if peak < 1000 {
		t.Fatalf("selected track waveform is silent: peak %d", peak)
	}

	decoder, err := OpenAudioContextChoice(t.Context(), source, AudioChoiceFor(info))
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]float32, 4096)
	n, err := decoder.Read(pcm)
	decoder.Close()
	if err != nil || n == 0 {
		t.Fatalf("preview read: %d, %v", n, err)
	}
	var previewPeak float32
	for _, sample := range pcm[:n] {
		previewPeak = max(previewPeak, float32(math.Abs(float64(sample))))
	}
	if previewPeak <= .01 {
		t.Fatalf("preview did not use the selected audible track: peak %f", previewPeak)
	}

	exported, err := ExportChoice(t.Context(), source, dir, "selected-track",
		[]timeline.Span{{End: info.Duration}}, discardProgress, AudioChoiceFor(info))
	if err != nil {
		t.Fatal(err)
	}
	probe, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=sample_rate,channels", "-of", "csv=p=0", exported).CombinedOutput()
	if err != nil || !bytes.Contains(probe, []byte("48000")) {
		t.Fatalf("export did not keep the selected track: %s, %v", probe, err)
	}

	firstInfo, firstPeaks, err := WaveformChoice(t.Context(), source, discardProgress, FirstAudioChoice())
	if err != nil {
		t.Fatal(err)
	}
	if firstInfo.Rate != 22050 || firstInfo.AudioTrack != 0 {
		t.Fatalf("legacy first-track selection changed: %+v", firstInfo)
	}
	for _, value := range firstPeaks {
		if value.Min != 0 || value.Max != 0 {
			t.Fatalf("legacy selection did not read the first silent track: %+v", value)
		}
	}
	if _, _, err := WaveformChoice(t.Context(), source, discardProgress,
		AudioChoice{Track: info.AudioTrack, ID: info.AudioTrackID + 1000}); err == nil ||
		!strings.Contains(err.Error(), "所选音轨不可用") {
		t.Fatalf("missing project track was accepted: %v", err)
	}
}

func TestAudioTrackFallbackWithoutDefault(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate a multi-track fixture")
	}
	source := filepath.Join(t.TempDir(), "no-default.mkv")
	out, err := exec.Command(ffmpeg, "-v", "error",
		"-f", "lavfi", "-i", "sine=frequency=330:sample_rate=22050:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=880:sample_rate=48000:duration=1",
		"-map", "0:a:0", "-map", "1:a:0", "-c:a", "flac",
		"-disposition:a:0", "0", "-disposition:a:1", "0", source).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	info, _, err := Waveform(t.Context(), source, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	if info.AudioTrack != 0 || info.Rate != 22050 || info.AudioDefault {
		t.Fatalf("first decodable fallback selected %+v", info)
	}
}

func toneFixture(t *testing.T) string {
	return stereoFixture(t, 12000, 0, func(int16) int16 { return 0 })
}

func stereoFixture(t *testing.T, peak, background int16, right func(int16) int16) string {
	t.Helper()
	const rate = 48000
	const length = rate * 2
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	order := binary.LittleEndian
	_ = binary.Write(&wav, order, uint32(36+length*4))
	wav.WriteString("WAVEfmt ")
	for _, value := range []uint32{16, 2<<16 | 1, rate, rate * 4, 16<<16 | 4} {
		_ = binary.Write(&wav, order, value)
	}
	wav.WriteString("data")
	_ = binary.Write(&wav, order, uint32(length*4))
	for i := range length {
		amplitude := background
		if i >= rate/4 && i < rate*3/4 || i >= rate && i < rate*3/2 {
			amplitude = peak
		}
		v := int16(float64(amplitude) * math.Sin(float64(i)*2*math.Pi*440/rate))
		_ = binary.Write(&wav, order, v)
		_ = binary.Write(&wav, order, right(v))
	}
	path := filepath.Join(t.TempDir(), "两段口播.wav")
	if err := os.WriteFile(path, wav.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWAVRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := toneFixture(t)
	info, peaks, err := Waveform(ctx, path, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	if info.Duration != 2*timeline.Second || info.Rate != 48000 || info.Channels != 2 || len(peaks) != 375 {
		t.Fatalf("metadata %+v with %d peaks", info, len(peaks))
	}
	clips, err := Detect(ctx, path, timeline.Settings{Threshold: -40}, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	kept := timeline.Kept(clips)
	expected := []timeline.Span{{Start: 250000, End: 750000}, {Start: 1000000, End: 1500000}}
	if len(kept) != len(expected) {
		t.Fatalf("detected %+v", clips)
	}
	for i, s := range kept {
		if math.Abs(float64(s.Start-expected[i].Start)) > 25 || math.Abs(float64(s.End-expected[i].End)) > 25 {
			t.Fatalf("cut exceeds one 48 kHz sample: %+v", kept)
		}
	}
	want := []timeline.Span{{Start: 267500, End: 700000}, {Start: 1050000, End: 1440000}}
	dest := t.TempDir()
	one, err := Export(ctx, path, dest, "结果", want, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	two, err := Export(ctx, path, dest, "结果", want, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(one) != "结果.wav" || filepath.Base(two) != "结果 (2).wav" {
		t.Fatalf("collision handling: %s %s", one, two)
	}
	rendered, _, err := Waveform(ctx, one, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	if rendered.Duration != 822500 || rendered.Rate != 48000 || rendered.Channels != 2 {
		t.Fatalf("unexpected merged result: %+v", rendered)
	}

	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err = Export(canceled, path, dest, "已取消", want, func(float64) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := Export(ctx, path, dest, "过短", []timeline.Span{{End: 1}}, discardProgress); err == nil {
		t.Fatal("sub-sample selection should fail before publishing a WAV")
	}
	files, err := filepath.Glob(filepath.Join(dest, "*"))
	if err != nil || !reflect.DeepEqual(files, []string{two, one}) {
		t.Fatalf("unexpected output directory: %v %v", files, err)
	}
}

func TestCancelWaveformAndPadding(t *testing.T) {
	source := toneFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, _, err := Waveform(ctx, source, func(float64) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel analysis during decode: %v", err)
	}
	if _, _, err := Waveform(ctx, "missing.wav", discardProgress); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel analysis before opening a file: %v", err)
	}
	writer := audioWriter{ctx: ctx}
	if err := writer.silence(1_000_000); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel while padding audio: %v", err)
	}
}

func TestMPEGPSMP2Audio(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate an MPEG-PS fixture")
	}
	source := filepath.Join(t.TempDir(), "sample.mpg")
	out, err := exec.Command(ffmpeg, "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=duration=1:size=160x120:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1",
		"-c:v", "mpeg2video", "-c:a", "mp2", "-f", "mpeg", source).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	info, peaks, err := Waveform(t.Context(), source, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Video || info.Duration <= 0 || len(peaks) == 0 {
		t.Fatalf("MPEG-PS metadata = %+v, peaks = %d", info, len(peaks))
	}
}

func checkCombinedAnalysis(t *testing.T, source string) {
	t.Helper()
	ctx := t.Context()
	info, peaks, err := Waveform(ctx, source, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	automatic := timeline.AutomaticThreshold(peaks)
	for _, settings := range []timeline.Settings{
		{Threshold: -40},
		{Threshold: -65, OnlyEnds: true},
		{MinPause: 280_000, Before: 100_000, After: 120_000, BreathMargin: 10},
		{MinPause: 200_000, Before: 65_000, After: 80_000, BreathMargin: 7},
		{MinPause: 140_000, Before: 35_000, After: 50_000, BreathMargin: 4},
	} {
		want := settings
		if want.MinPause > 0 {
			want.Threshold = automatic
		}
		clips, err := Detect(ctx, source, want, discardProgress)
		if err != nil {
			t.Fatal(err)
		}
		result, err := AnalyzeAudio(ctx, source, settings, discardProgress, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.Info != info || result.Automatic != automatic || !reflect.DeepEqual(result.Peaks, peaks) {
			t.Fatalf("combined analysis changed the metadata, waveform or automatic threshold")
		}
		if !reflect.DeepEqual(result.Clips, clips) {
			t.Fatalf("settings %+v: combined cuts %v, separate cuts %v", settings, result.Clips, clips)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	result, err := AnalyzeAudio(canceled, source, timeline.Settings{MinPause: 200_000}, func(float64) { cancel() }, nil)
	if !errors.Is(err, context.Canceled) || len(result.Clips) != 0 {
		t.Fatalf("canceled combined analysis published cuts %v, error %v", result.Clips, err)
	}
}

func TestAudioAnalysisPublishesOpeningWave(t *testing.T) {
	source := filepath.Join(t.TempDir(), "long-audio.wav")
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i",
		"sine=frequency=440:sample_rate=8000:duration=32", source).CombinedOutput()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			t.Skip("ffmpeg CLI is used to generate a WAV fixture")
		}
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	var opening []timeline.Peak
	result, err := AnalyzeAudio(t.Context(), source, timeline.Settings{Threshold: -40},
		func(progress float64) {
			// Keep the task running long enough to exercise the delayed preview.
			if progress == 0 {
				time.Sleep(250 * time.Millisecond)
			}
		}, func(info Info, peaks []timeline.Peak) {
			if opening != nil || info.Duration != 32*timeline.Second {
				t.Fatalf("unexpected opening preview: %+v", info)
			}
			opening = peaks
		})
	if err != nil {
		t.Fatal(err)
	}
	want := (30*8000 + timeline.PeakSamples - 1) / timeline.PeakSamples
	if len(opening) != want || !reflect.DeepEqual(opening, result.Peaks[:want]) {
		t.Fatalf("opening waveform contains %d bins, want %d", len(opening), want)
	}
	before := result.Peaks[0]
	opening[0] = timeline.Peak{}
	if result.Peaks[0] != before {
		t.Fatal("opening waveform shares storage with the completed waveform")
	}
}

func TestParallelAudioAnalysisMatchesSequential(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate the long analysis fixture")
	}
	path := filepath.Join(t.TempDir(), "long-voicing.wav")
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i",
		"aevalsrc='if(lt(mod(t,4),3),0.2*sin(2*PI*180*t),0)':s=8000:d=40", path).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}
	previous := analysisParallelAfter
	t.Cleanup(func() { analysisParallelAfter = previous })
	for _, settings := range []timeline.Settings{
		{MinPause: 200_000, Before: 65_000, After: 80_000, BreathMargin: 7},
		{Threshold: -40, Before: 65_000, After: 80_000},
	} {
		analysisParallelAfter = int64(24 * time.Hour)
		sequential, err := AnalyzeAudio(t.Context(), path, settings, discardProgress, nil)
		if err != nil {
			t.Fatal(err)
		}
		analysisParallelAfter = 0
		parallel, err := AnalyzeAudio(t.Context(), path, settings, discardProgress, nil)
		if err != nil {
			t.Fatal(err)
		}
		if sequential.Info != parallel.Info || sequential.Automatic != parallel.Automatic {
			t.Fatalf("settings %+v: metadata differs: %+v / %+v", settings, sequential.Info, parallel.Info)
		}
		if !reflect.DeepEqual(sequential.Peaks, parallel.Peaks) {
			t.Fatalf("settings %+v: peaks differ: %d / %d", settings, len(sequential.Peaks), len(parallel.Peaks))
		}
		if !reflect.DeepEqual(sequential.PauseWindows, parallel.PauseWindows) {
			t.Fatalf("settings %+v: pause windows differ: %d / %d", settings, len(sequential.PauseWindows), len(parallel.PauseWindows))
		}
		if len(sequential.Clips) != len(parallel.Clips) {
			t.Fatalf("settings %+v: clips differ:\nsequential: %v\nparallel: %v", settings, sequential.Clips, parallel.Clips)
		}
		for i := range sequential.Clips {
			left, right := sequential.Clips[i], parallel.Clips[i]
			if left.Keep != right.Keep || abs64(left.Start-right.Start) > 1000 || abs64(left.End-right.End) > 1000 {
				t.Fatalf("settings %+v: clips differ:\nsequential: %v\nparallel: %v", settings, sequential.Clips, parallel.Clips)
			}
		}
	}
	pauseSettings := timeline.Settings{MinPause: 200_000, Before: 65_000, After: 80_000, BreathMargin: 7}
	analysis, err := AnalyzeAudio(t.Context(), path, pauseSettings, discardProgress, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved := pauseSettings
	resolved.Threshold = analysis.Automatic
	windowsBefore := slices.Clone(analysis.PauseWindows)
	clips, err := ClipsFromPauseWindows(t.Context(), analysis.Info, analysis.PauseWindows, resolved)
	if err != nil || !reflect.DeepEqual(clips, analysis.Clips) {
		t.Fatalf("cached pause windows changed clips: %v, %v", clips, err)
	}
	if !slices.Equal(windowsBefore, analysis.PauseWindows) {
		t.Fatal("resolving cached pause windows modified the cached analysis")
	}
}

func TestParallelAudioAnalysisHandlesEarlyAudioEnd(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("parallel analysis needs multiple CPUs")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate the phone-style fixture")
	}
	path := filepath.Join(t.TempDir(), "phone-aac.mp4")
	out, err := exec.Command(ffmpeg, "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=s=160x90:r=10:d=40",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=8",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-b:a", "64k",
		"-movflags", "+faststart", path).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	settings := timeline.Settings{MinPause: 200_000, Before: 65_000, After: 80_000, BreathMargin: 7}
	previous := analysisParallelAfter
	t.Cleanup(func() { analysisParallelAfter = previous })
	analysisParallelAfter = int64(24 * time.Hour)
	sequential, err := AnalyzeAudio(t.Context(), path, settings, discardProgress, nil)
	if err != nil {
		t.Fatalf("sequential analysis: %v", err)
	}
	analysisParallelAfter = 0
	parallel, err := AnalyzeAudio(t.Context(), path, settings, discardProgress, nil)
	if err != nil {
		t.Fatalf("parallel analysis: %v", err)
	}
	if sequential.Info != parallel.Info || !reflect.DeepEqual(sequential.Peaks, parallel.Peaks) ||
		!reflect.DeepEqual(sequential.PauseWindows, parallel.PauseWindows) {
		for i := range sequential.Peaks {
			if sequential.Peaks[i] != parallel.Peaks[i] {
				t.Logf("peak[%d] seq=%v par=%v", i, sequential.Peaks[i], parallel.Peaks[i])
				break
			}
		}
		for i := range sequential.PauseWindows {
			if sequential.PauseWindows[i] != parallel.PauseWindows[i] {
				t.Logf("window[%d] seq=%+v par=%+v", i, sequential.PauseWindows[i], parallel.PauseWindows[i])
				break
			}
		}
		t.Fatalf("parallel result differs: peaks %d/%d, windows %d/%d",
			len(sequential.Peaks), len(parallel.Peaks), len(sequential.PauseWindows), len(parallel.PauseWindows))
	}
	if len(sequential.Clips) != len(parallel.Clips) {
		t.Fatalf("parallel clips differ: %v / %v", sequential.Clips, parallel.Clips)
	}
	for i := range sequential.Clips {
		left, right := sequential.Clips[i], parallel.Clips[i]
		if left.Keep != right.Keep || abs64(left.Start-right.Start) > 1000 || abs64(left.End-right.End) > 1000 {
			t.Fatalf("parallel clips differ: %v / %v", sequential.Clips, parallel.Clips)
		}
	}
}

func abs64(value int64) int64 {
	if value < 0 {
		return -value
	}
	return value
}

func TestAutomaticDetectionUsesAllChannels(t *testing.T) {
	for _, tt := range []struct {
		name             string
		peak, background int16
		right            func(int16) int16
	}{
		{"opposite phase", 12000, 0, func(v int16) int16 { return -v }},
		{"one channel", 12000, 0, func(int16) int16 { return 0 }},
		{"quiet speech level", 40, 0, func(v int16) int16 { return v }},
		{"continuous background", 6000, 120, func(v int16) int16 { return v }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			path := stereoFixture(t, tt.peak, tt.background, tt.right)
			checkCombinedAnalysis(t, path)
			_, peaks, err := Waveform(ctx, path, discardProgress)
			if err != nil {
				t.Fatal(err)
			}
			threshold := timeline.AutomaticThreshold(peaks)
			clips, err := Detect(ctx, path, timeline.Settings{Threshold: threshold}, discardProgress)
			if err != nil {
				t.Fatal(err)
			}
			want := []timeline.Span{{Start: 250000, End: 750000}, {Start: 1000000, End: 1500000}}
			kept := timeline.Kept(clips)
			if len(kept) != len(want) {
				t.Fatalf("threshold %.1f dB retained %v, want %v", threshold, kept, want)
			}
			for i, span := range kept {
				if math.Abs(float64(span.Start-want[i].Start)) > 1500 || math.Abs(float64(span.End-want[i].End)) > 1500 {
					t.Fatalf("threshold %.1f dB retained %v, want %v", threshold, kept, want)
				}
			}
		})
	}
}

func TestDetectFrameBoundaries(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate Matroska fixtures")
	}
	for _, tc := range []struct {
		name, audio, filter string
		kept                []timeline.Span
	}{
		{
			name:   "two gaps in one decoded frame",
			audio:  "aevalsrc='0.2*(lt(n,80)+between(n,960,1039)+gte(n,1920))':s=8000:d=1",
			filter: "asetnsamples=n=4096:p=0",
			kept:   []timeline.Span{{End: 10000}, {Start: 120000, End: 130000}, {Start: 240000, End: 1000000}},
		},
		{
			name:   "missing audio between frames",
			audio:  "sine=frequency=440:sample_rate=8000:duration=2",
			filter: "aselect='not(between(t,0.5,1.5))'",
			kept:   []timeline.Span{{End: 512000}, {Start: 1536000, End: 2000000}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "gaps.mkv")
			out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", tc.audio,
				"-af", tc.filter, "-c:a", "pcm_s16le", source).CombinedOutput()
			if err != nil {
				t.Fatalf("fixture: %v\n%s", err, out)
			}
			clips, err := Detect(context.Background(), source, timeline.Settings{Threshold: -40}, discardProgress)
			if err != nil {
				t.Fatal(err)
			}
			if kept := timeline.Kept(clips); !reflect.DeepEqual(kept, tc.kept) {
				t.Fatalf("retained %v, want %v", kept, tc.kept)
			}
			checkCombinedAnalysis(t, source)
		})
	}
}

func TestPausePresetsRemoveBreathsAndProtectSpeech(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to create the PCM fixture")
	}
	const rate = 16000
	random := rand.New(rand.NewPCG(17, 39))
	var samples bytes.Buffer
	for i := range rate * 4 {
		ms := i * 1000 / rate
		phase := float64(i) * 2 * math.Pi * 175 / rate
		voice := math.Sin(phase) + .25*math.Sin(2*phase)
		noise := 2*random.Float64() - 1
		var sample float64
		switch {
		case ms >= 200 && ms < 700, ms >= 2175 && ms < 2600, ms >= 2700 && ms < 3100:
			sample = .16 * voice
		case ms >= 700 && ms < 800, ms >= 2600 && ms < 2700:
			sample = .035 * noise
		case ms >= 950 && ms < 1275, ms >= 3300 && ms < 3650:
			sample = .045 * noise
		case ms >= 1550 && ms < 2000:
			sample = .008 * voice
		}
		samples.Write(binary.LittleEndian.AppendUint16(nil, uint16(int16(sample*32767))))
	}
	source := filepath.Join(t.TempDir(), "voicing.wav")
	cmd := exec.Command(ffmpeg, "-v", "error", "-f", "s16le", "-ar", "16000", "-ac", "1", "-i", "-", source)
	cmd.Stdin = &samples
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}
	for _, preset := range []struct {
		pause, before, after int64
		margin               float64
		cutsShortPause       bool
	}{
		{280_000, 100_000, 120_000, 10, false},
		{200_000, 65_000, 80_000, 7, false},
		{140_000, 35_000, 50_000, 4, true},
	} {
		settings := timeline.Settings{Threshold: -36, MinPause: preset.pause, BreathMargin: preset.margin,
			Before: preset.before, After: preset.after}
		clips, err := Detect(context.Background(), source, settings, discardProgress)
		if err != nil {
			t.Fatal(err)
		}
		keeps := func(clips []timeline.Clip, at int64) bool {
			t.Helper()
			for _, clip := range clips {
				if clip.Start <= at && at < clip.End {
					return clip.Keep
				}
			}
			t.Fatalf("no clip for %d", at)
			return false
		}
		if keeps(clips, 1_100_000) || keeps(clips, 3_450_000) ||
			!keeps(clips, 720_000) || !keeps(clips, 1_750_000) || !keeps(clips, 2_650_000) ||
			keeps(clips, 2_090_000) == preset.cutsShortPause {
			t.Fatalf("unexpected speech/breath cuts at %d µs minimum: %v", preset.pause, clips)
		}
		settings.OnlyEnds = true
		ends, err := Detect(context.Background(), source, settings, discardProgress)
		if err != nil || !keeps(ends, 1_100_000) {
			t.Fatalf("ends-only mode removed an internal pause: %v, %v", ends, err)
		}
	}
}

func TestExportKeepsContinuousMatroskaAudio(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate Matroska fixtures")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "constant.mkv")
	if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "aevalsrc=0.25:s=48000:d=2",
		"-c:a", "pcm_s16le", source).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}
	result, err := Export(context.Background(), source, dir, "result", []timeline.Span{{End: 2 * timeline.Second}}, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{source, result} {
		pcm, err := exec.Command(ffmpeg, "-v", "error", "-i", path, "-f", "s16le", "-").Output()
		if err != nil || len(pcm) != 192_000 {
			t.Fatalf("%s: %d PCM bytes, %v", path, len(pcm), err)
		}
		for i := 0; i < len(pcm); i += 2 {
			if sample := binary.LittleEndian.Uint16(pcm[i:]); sample != 8192 {
				t.Fatalf("%s: sample %d = %d, want 8192", path, i/2, sample)
			}
		}
	}
}

func TestSDRExportPreservesColor(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate video fixtures")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe CLI is used to verify video color metadata")
	}
	for _, colorRange := range []string{"tv", "pc"} {
		t.Run(colorRange, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "bt709.mp4")
			if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=160x120:r=24:d=1",
				"-f", "lavfi", "-i", "sine=d=1", "-c:v", "libx264", "-pix_fmt", "yuv420p",
				"-colorspace", "bt709", "-color_trc", "bt709", "-color_primaries", "bt709", "-color_range", colorRange,
				"-c:a", "aac", source).CombinedOutput(); err != nil {
				t.Fatalf("fixture: %v: %s", err, out)
			}
			result, err := export(context.Background(), source, dir, "result", []timeline.Span{{End: timeline.Second}}, true, true, discardProgress, defaultAudioChoice)
			if err != nil {
				t.Fatal(err)
			}
			rgb := func(path string) []byte {
				t.Helper()
				fields, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0",
					"-show_entries", "stream=color_space,color_range", "-of", "default=nw=1", path).Output()
				if err != nil || !bytes.Contains(fields, []byte("color_space=bt709")) || !bytes.Contains(fields, []byte("color_range="+colorRange)) {
					t.Fatalf("%s: unexpected color metadata: %s, %v", path, fields, err)
				}
				pixels, err := exec.Command(ffmpeg, "-v", "error", "-i", path, "-frames:v", "1", "-pix_fmt", "rgb24", "-f", "rawvideo", "-").Output()
				if err != nil || len(pixels) != 160*120*3 {
					t.Fatalf("%s: %d RGB bytes, %v", path, len(pixels), err)
				}
				center := (160*60 + 80) * 3
				return pixels[center : center+3]
			}
			before, after := rgb(source), rgb(result)
			for i := range before {
				if math.Abs(float64(before[i])-float64(after[i])) > 8 {
					t.Fatalf("source RGB %v, export RGB %v", before, after)
				}
			}
		})
	}
}

func TestHDRExportToneMapsPixels(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate and inspect HDR video")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe CLI is used to verify SDR metadata")
	}
	encoder, _ := exec.Command(ffmpeg, "-hide_banner", "-h", "encoder=libx264").Output()
	if !bytes.Contains(encoder, []byte("yuv420p10le")) {
		t.Skip("fixture generator needs 10-bit libx264")
	}
	for _, transfer := range []string{"smpte2084", "arib-std-b67"} {
		t.Run(transfer, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "hdr.mp4")
			out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i",
				"nullsrc=s=1920x1080:r=12:d=1,format=yuv420p10le,geq=lum='if(lt(X,640),350,if(lt(X,1280),723,900))':cb=512:cr=512",
				"-f", "lavfi", "-i", "sine=d=1", "-c:v", "libx264", "-preset", "ultrafast", "-qp", "0",
				"-x264-params", "colorprim=bt2020:transfer="+transfer+":colormatrix=bt2020nc",
				"-color_primaries", "bt2020",
				"-color_trc", transfer, "-colorspace", "bt2020nc", "-color_range", "tv",
				"-c:a", "aac", "-movflags", "+write_colr", source).CombinedOutput()
			if err != nil {
				t.Fatalf("fixture: %v\n%s", err, out)
			}
			preview, err := OpenVideoPreview(t.Context(), source, AudioChoice{Track: -1})
			if err != nil {
				t.Fatal(err)
			}
			_, picture, err := preview.Next()
			preview.Close()
			if err != nil {
				t.Fatalf("HDR preview: %v", err)
			}
			left := picture.RGBAAt(picture.Bounds().Dx()/6, picture.Bounds().Dy()/2).R
			middle := picture.RGBAAt(picture.Bounds().Dx()/2, picture.Bounds().Dy()/2).R
			right := picture.RGBAAt(picture.Bounds().Dx()*5/6, picture.Bounds().Dy()/2).R
			if !(left < middle && middle < right) {
				t.Fatalf("HDR preview lost tonal detail: %d %d %d", left, middle, right)
			}
			path, err := Export(context.Background(), source, dir, "sdr", []timeline.Span{{End: 900000}}, discardProgress)
			if err != nil {
				t.Fatal(err)
			}
			out, err = exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0",
				"-show_entries", "stream=color_space,color_transfer,color_primaries", "-of", "csv=p=0", path).CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "bt709,bt709,bt709" {
				t.Fatalf("SDR color metadata: %v\n%s", err, out)
			}
			pixels, err := exec.Command(ffmpeg, "-v", "error", "-i", path, "-map", "0:v:0",
				"-frames:v", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "-").Output()
			const size = 1920 * 1080
			if err != nil || len(pixels) < size {
				t.Fatalf("decode SDR pixels: %v, %d bytes", err, len(pixels))
			}
			var levels [3]int
			for y := 30; y < 1080; y += 60 {
				for band := range levels {
					levels[band] += int(pixels[y*1920+band*640+320])
				}
			}
			for band := range levels {
				levels[band] /= 18
			}
			if levels[0]+15 >= levels[1] || levels[1]+10 >= levels[2] {
				t.Fatalf("HDR tone mapping lost separation between levels: %v", levels)
			}
			// A bit-depth-only conversion would leave the luma near 181.
			if levels[1] >= 176 && levels[1] <= 186 {
				t.Fatalf("luma still looks like quantized HDR: %v", levels)
			}
		})
	}
}

func TestVideoExportExcludesRemovedAudio(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate the video fixture")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mkv")
	const audio = "aevalsrc='sin(2*PI*440*t)*if(between(t,0.5,1.5),0.8,0.015)':s=48000:d=2"
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x240:r=24:d=2",
		"-f", "lavfi", "-i", audio, "-c:v", "mpeg4", "-c:a", "pcm_s16le", source).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, out)
	}
	ctx := context.Background()
	spans := []timeline.Span{{End: 500000}, {Start: 1500000, End: 2000000}}
	path, err := Export(ctx, source, dir, "cut", spans, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	info, peaks, err := Waveform(ctx, path, discardProgress)
	if err != nil || !info.Video || math.Abs(float64(info.Duration-timeline.Second)) > 25000 {
		t.Fatalf("export metadata %+v: %v", info, err)
	}
	var amplitude int
	for _, peak := range peaks {
		amplitude = max(amplitude, -int(peak.Min), int(peak.Max))
	}
	if amplitude < 200 || amplitude > 1600 {
		t.Fatalf("export should contain only the quiet retained tones, got peak %d", amplitude)
	}
}

func TestVideoCut(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used only to generate the test fixture")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe CLI is used only to independently check the result")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "varied-keyframes.mp4")
	output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=duration=2:size=320x180:rate=30",
		"-i", toneFixture(t), "-c:v", "mpeg4", "-g", "60", "-bf", "2", "-vf", "select='not(eq(mod(n,5),1))'",
		"-fps_mode", "vfr", "-c:a", "aac", source).CombinedOutput()
	if err != nil {
		t.Fatalf("creating fixture: %v %s", err, output)
	}
	for _, test := range []struct {
		name  string
		spans []timeline.Span
		want  float64
	}{
		{"joined", []timeline.Span{{Start: 342000, End: 713000}, {Start: 1123000, End: 1434000}}, .682},
		{"partial frame", []timeline.Span{{Start: 500000, End: 510000}}, .010},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, err := Export(t.Context(), source, dir, "cut", test.spans, discardProgress)
			if err != nil {
				t.Fatal(err)
			}
			output, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "stream=codec_name,duration", "-of", "csv=p=0", path).CombinedOutput()
			if err != nil {
				t.Fatalf("checking result: %v %s", err, output)
			}
			lines := strings.Fields(string(output))
			for _, codec := range []string{"h264", "aac"} {
				found := false
				for _, line := range lines {
					name, raw, _ := strings.Cut(line, ",")
					if name != codec {
						continue
					}
					value, err := strconv.ParseFloat(raw, 64)
					if err != nil || math.Abs(value-test.want) > .001 {
						t.Fatalf("%s stream duration: %s, want %.3f (%v)", codec, raw, test.want, err)
					}
					found = true
				}
				if !found {
					t.Fatalf("missing %s: %s", codec, output)
				}
			}
		})
	}
	t.Run("sub-millisecond AAC", func(t *testing.T) {
		spans := []timeline.Span{{Start: 500_000, End: 500_400}}
		path, err := Export(t.Context(), source, dir, "short", spans, discardProgress)
		if err != nil {
			t.Fatal(err)
		}
		pcm, err := exec.Command(ffmpeg, "-v", "error", "-i", path, "-map", "0:a:0", "-f", "s16le", "-").Output()
		if err != nil {
			t.Fatalf("decoding audio: %v", err)
		}
		// 400 microseconds round to 19 stereo samples at 48 kHz.
		if len(pcm) != 19*2*2 {
			t.Fatalf("decoded %d PCM bytes, want 76", len(pcm))
		}
	})
}

func TestH264ExportKeepsSourceSize(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used only to generate the test fixture")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe CLI is used only to independently check the result")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mp4")
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=duration=2:size=1920x1080:rate=24",
		"-i", toneFixture(t), "-c:v", "libx264", "-preset", "ultrafast", "-g", "48", "-c:a", "aac", source).CombinedOutput()
	if strings.Contains(string(out), "Unknown encoder") {
		t.Skip("fixture generator needs libx264")
	}
	if err != nil {
		t.Fatalf("creating H.264 fixture: %v %s", err, out)
	}
	spans := []timeline.Span{{Start: 142000, End: 603000}, {Start: 930000, End: 1420000}}
	path, err := Export(t.Context(), source, dir, "cut", spans, discardProgress)
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height,duration", "-of", "csv=p=0:s=x", path).CombinedOutput()
	if err != nil {
		t.Fatalf("checking video: %v %s", err, output)
	}
	parts := strings.Split(strings.TrimSpace(string(output)), "x")
	if len(parts) != 3 || strings.Join(parts[:2], "x") != "1920x1080" {
		t.Fatalf("unexpected frame dimensions: %s", output)
	}
	if duration, parseErr := strconv.ParseFloat(parts[2], 64); parseErr != nil || math.Abs(duration-.951) > .04 {
		t.Fatalf("unexpected video duration: %s", output)
	}
	if out, err := exec.Command(ffmpeg, "-v", "error", "-xerror", "-i", path, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Fatalf("decoding video: %v %s", err, out)
	}
}

func TestIndexedExportMatchesSequential(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg CLI is used to generate and compare the test fixture")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe CLI is used to check the output timestamps")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "indexed.mp4")
	// AAC PNS depends on previous packets; disable it so indexed and sequential PCM match.
	out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=duration=19:size=640x360:rate=24",
		"-f", "lavfi", "-i", "aevalsrc=0.3*sin(2*PI*(300*t+11*t*t)):s=48000:d=19",
		"-c:v", "libx264", "-preset", "fast", "-g", "24", "-bf", "2", "-c:a", "aac", "-aac_pns", "0", source).CombinedOutput()
	if strings.Contains(string(out), "Unknown encoder") {
		t.Skip("fixture generator needs libx264")
	}
	if err != nil {
		t.Fatalf("creating indexed fixture: %v %s", err, out)
	}
	spans := []timeline.Span{{Start: 5142000, End: 5763000}, {Start: 16473000, End: 17461000}}
	var results []string
	for _, skipGaps := range []bool{true, false} {
		last := -1.0
		started := time.Now()
		path, err := export(context.Background(), source, dir, "cut", spans, false, skipGaps, func(value float64) {
			if value < last {
				t.Errorf("progress decreased: %f to %f", last, value)
			}
			last = value
		}, defaultAudioChoice)
		if err != nil || last != 1 {
			t.Fatalf("export (skip=%t): %v, progress %f", skipGaps, err, last)
		}
		t.Logf("export (skip=%t): %s", skipGaps, time.Since(started).Round(time.Millisecond))
		results = append(results, path)
	}

	read := func(binary string, args ...string) []byte {
		t.Helper()
		out, err := exec.Command(binary, args...).Output()
		if err != nil {
			t.Fatalf("checking export with %s: %v", binary, err)
		}
		return out
	}
	packetTimes := func(path string) []byte {
		return read(ffprobe, "-v", "error", "-show_entries", "packet=stream_index,pts,duration", "-of", "csv=p=0", path)
	}
	if !bytes.Equal(packetTimes(results[0]), packetTimes(results[1])) {
		t.Error("seeking changed audio or video packet timestamps")
	}
	pcm := func(path string) []byte {
		return read(ffmpeg, "-v", "error", "-i", path, "-map", "0:a:0", "-f", "s16le", "-")
	}
	if !bytes.Equal(pcm(results[0]), pcm(results[1])) {
		t.Error("seeking changed decoded audio samples")
	}
	comparison, err := exec.Command(ffmpeg, "-hide_banner", "-nostats", "-i", results[0], "-i", results[1],
		"-lavfi", "ssim", "-an", "-f", "null", "-").CombinedOutput()
	_, raw, found := strings.Cut(string(comparison), "All:")
	if err != nil || !found {
		t.Fatalf("comparing decoded video: %v %s", err, comparison)
	}
	score, err := strconv.ParseFloat(strings.Fields(raw)[0], 64)
	if err != nil || score < .995 {
		t.Fatalf("seeking changed decoded video: SSIM %f (%v)", score, err)
	}

}

func BenchmarkAudioAnalysis(b *testing.B) {
	source := os.Getenv("SILENCECUT_TEST_AUDIO")
	if source == "" {
		b.Skip("set SILENCECUT_TEST_AUDIO to an audio or video file with speech")
	}
	_, peaks, err := Waveform(b.Context(), source, discardProgress)
	if err != nil {
		b.Fatal(err)
	}
	automatic := timeline.AutomaticThreshold(peaks)
	b.Run("decode", func(b *testing.B) {
		for b.Loop() {
			if _, err := analyzeAudio(b.Context(), source, false, nil, discardProgress, nil, defaultAudioChoice); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("waveform", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := Waveform(b.Context(), source, discardProgress); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, mode := range []struct {
		name     string
		settings timeline.Settings
	}{
		{"preset", timeline.Settings{Threshold: automatic, MinPause: 200_000, Before: 65_000, After: 80_000, BreathMargin: 7}},
		{"custom", timeline.Settings{Threshold: -40, Before: 65_000, After: 80_000}},
	} {
		b.Run(mode.name+"/refilter", func(b *testing.B) {
			for b.Loop() {
				if _, err := Detect(b.Context(), source, mode.settings, discardProgress); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(mode.name+"/separate", func(b *testing.B) {
			for b.Loop() {
				_, peaks, err := Waveform(b.Context(), source, discardProgress)
				if err != nil {
					b.Fatal(err)
				}
				threshold := timeline.AutomaticThreshold(peaks)
				settings := mode.settings
				if settings.MinPause > 0 {
					settings.Threshold = threshold
				}
				if _, err := Detect(b.Context(), source, settings, discardProgress); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(mode.name+"/combined", func(b *testing.B) {
			for b.Loop() {
				if _, err := AnalyzeAudio(b.Context(), source, mode.settings, discardProgress, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkLongVideoExport(b *testing.B) {
	source := os.Getenv("SILENCECUT_TEST_VIDEO")
	if source == "" {
		b.Skip("set SILENCECUT_TEST_VIDEO to a long video with pauses")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		b.Fatal(err)
	}
	ctx := b.Context()
	info, peaks, err := Waveform(ctx, source, discardProgress)
	if err != nil {
		b.Fatal(err)
	}
	if !info.Video || info.Duration < 60*timeline.Second {
		b.Fatalf("expected at least a minute of video: %+v", info)
	}
	settings := timeline.Settings{Threshold: timeline.AutomaticThreshold(peaks), MinPause: 200_000, Before: 65_000, After: 80_000, BreathMargin: 7}
	clips, err := Detect(ctx, source, settings, discardProgress)
	if err != nil {
		b.Fatal(err)
	}
	spans := timeline.Kept(clips)
	var duration int64
	for _, span := range spans {
		duration += span.End - span.Start
	}
	if len(spans) < 2 || duration >= info.Duration {
		b.Fatalf("expected multiple retained parts, got %d", len(spans))
	}
	for _, mode := range []string{"auto", "software"} {
		b.Run(mode, func(b *testing.B) {
			b.Setenv("SILENCECUT_VIDEO_ACCELERATION", mode)
			dir := b.TempDir()
			for b.Loop() {
				path, err := Export(b.Context(), source, dir, "cut", spans, discardProgress)
				if err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				out, err := exec.Command(ffprobe, "-v", "error", "-show_entries",
					"format=duration", "-of", "csv=p=0", path).CombinedOutput()
				if err != nil {
					b.Fatalf("checking export duration: %v %s", err, out)
				}
				actual, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
				if err != nil || math.Abs(actual-float64(duration)/float64(timeline.Second)) > .1 {
					b.Fatalf("unexpected export duration %s for %d µs of retained media", out, duration)
				}
				if err := os.Remove(path); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
			b.ReportMetric(float64(info.Duration)/float64(timeline.Second), "source-s")
			b.ReportMetric(float64(duration)/float64(timeline.Second), "output-s")
		})
	}
}

func TestEdgeGuards(t *testing.T) {
	if got := fraction(10, 0); got != 0 || math.IsNaN(got) {
		t.Fatalf("fraction with zero total = %v", got)
	}
	windows := []PauseWindow{{Pitch: 0}, {Pitch: 0}, {Pitch: 0}, {Pitch: 0}}
	if sustainedPitch(windows, 1) {
		t.Fatal("sustainedPitch must return false when pitch is zero")
	}
}
