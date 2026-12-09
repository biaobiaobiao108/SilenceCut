package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func TestAnalysisCacheRoundTrip(t *testing.T) {
	dir, source, file, info := analysisCacheFixture(t)
	audio := media.AudioChoice{Track: 2, ID: 7}
	peaks := []timeline.Peak{{Min: -1200, Max: 1400}, {Min: -32768, Max: 32767}, {Max: 900}}
	windows := []media.PauseWindow{
		{Level: -42.5, VoicedLevel: -48.25, Peak: -30.5, Pitch: 180},
		{Level: -80, VoicedLevel: -90, Peak: -75},
	}
	cache := newAnalysisCache(dir)
	if err := cache.storeAnalysis(source, stampOf(file), audio, info, peaks, windows); err != nil {
		t.Fatal(err)
	}
	got, ok := cache.loadAnalysis(source, stampOf(file), audio)
	if !ok || got.Info != info || !slices.Equal(got.Peaks, peaks) || !slices.Equal(got.PauseWindows, windows) {
		t.Fatalf("cache round trip = %+v, %t", got, ok)
	}
}

func TestAnalysisCacheRejectsChangedSourceAndAudio(t *testing.T) {
	dir, source, file, info := analysisCacheFixture(t)
	audio := media.AudioChoice{Track: 1}
	peaks := []timeline.Peak{{Min: -100, Max: 100}}
	cache := newAnalysisCache(dir)
	if err := cache.store(source, stampOf(file), audio, info, peaks); err != nil {
		t.Fatal(err)
	}
	future := file.ModTime().Add(time.Second)
	if err := os.Chtimes(source, future, future); err != nil {
		t.Fatal(err)
	}
	changed, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := cache.load(source, stampOf(changed), audio); ok {
		t.Fatal("cache accepted a changed source stamp")
	}
	if _, _, ok := cache.load(source, stampOf(file), media.AudioChoice{Track: 2}); ok {
		t.Fatal("cache accepted a different audio track")
	}
}

func TestAnalysisCacheIgnoresCorruptEntry(t *testing.T) {
	dir, source, file, info := analysisCacheFixture(t)
	cache := newAnalysisCache(dir)
	audio := media.AudioChoice{Track: 1}
	if err := cache.store(source, stampOf(file), audio, info, []timeline.Peak{{Min: -1, Max: 1}}); err != nil {
		t.Fatal(err)
	}
	path := cache.file(source)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := cache.load(source, stampOf(file), audio); ok {
		t.Fatal("cache accepted a corrupt entry")
	}
}

func TestAnalysisCacheTrimsOldEntriesAndTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	cache := newAnalysisCache(dir)
	now := time.Now()
	for i, name := range []string{"oldest.scw", "old.scw", "new.scw", "newest.scw"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, make([]byte, 40), 0o600); err != nil {
			t.Fatal(err)
		}
		modified := now.Add(time.Duration(i-4) * time.Hour)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	stale := filepath.Join(dir, ".waveform-stale")
	fresh := filepath.Join(dir, ".waveform-fresh")
	for _, path := range []string{stale, fresh} {
		if err := os.WriteFile(path, make([]byte, 8), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(stale, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := cache.trim(100, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"oldest.scw", "old.scw"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was not removed: %v", name, err)
		}
	}
	for _, name := range []string{"new.scw", "newest.scw"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s was removed: %v", name, err)
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale temporary file was not removed: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh temporary file was removed: %v", err)
	}
}

func TestProjectSourceUsesWaveformCache(t *testing.T) {
	source := selectionExportFixture(t)
	info, _, err := media.Waveform(t.Context(), source, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	cache := newAnalysisCache(filepath.Join(t.TempDir(), "cache"))
	peaks := []timeline.Peak{{Min: -7, Max: 9}, {Min: -3, Max: 4}}
	if err := cache.store(source, stampOf(file), media.AudioChoiceFor(info), info, peaks); err != nil {
		t.Fatal(err)
	}
	loadedFile, loadedInfo, loadedPeaks, _, _, err := inspectProjectSourceCached(
		t.Context(), source, stampOf(file), info, false, false, func(float64) {}, cache,
	)
	if err != nil || loadedFile == nil || loadedInfo != info || !slices.Equal(loadedPeaks, peaks) {
		t.Fatalf("cached source load = %v, %+v, %+v, %v", loadedFile, loadedInfo, loadedPeaks, err)
	}
}

func TestProjectSourceRestoresCachedPauseWindows(t *testing.T) {
	source := selectionExportFixture(t)
	settings := timeline.Settings{MinPause: 200_000, Before: 65_000, After: 80_000, BreathMargin: 7}
	analysis, err := media.AnalyzeAudio(t.Context(), source, settings, func(float64) {}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(analysis.PauseWindows) == 0 {
		t.Fatal("analysis returned no pause windows")
	}
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	cache := newAnalysisCache(filepath.Join(t.TempDir(), "cache"))
	if err := cache.storeAnalysis(source, stampOf(file), media.AudioChoiceFor(analysis.Info), analysis.Info, analysis.Peaks, analysis.PauseWindows); err != nil {
		t.Fatal(err)
	}
	_, _, _, windows, _, err := inspectProjectSourceCached(
		t.Context(), source, stampOf(file), analysis.Info, false, false, func(float64) {}, cache,
	)
	if err != nil || !slices.Equal(windows, analysis.PauseWindows) {
		t.Fatalf("cached pause windows = %d, error %v", len(windows), err)
	}
}

func BenchmarkAnalysisCacheLoad(b *testing.B) {
	dir, source, file, info := analysisCacheFixture(b)
	audio := media.AudioChoice{Track: 1, ID: 3}
	cache := newAnalysisCache(dir)
	for _, tc := range []struct {
		name  string
		peaks int
	}{
		{"3m", 33_750},
		{"1h", 675_000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			peaks := make([]timeline.Peak, tc.peaks)
			for i := range peaks {
				value := int16(i%30000 + 1)
				peaks[i] = timeline.Peak{Min: -value, Max: value}
			}
			if err := cache.store(source, stampOf(file), audio, info, peaks); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(peaks) * 4))
			b.ReportAllocs()
			for b.Loop() {
				_, _, ok := cache.load(source, stampOf(file), audio)
				if !ok {
					b.Fatal("cache miss")
				}
			}
		})
	}
}

func analysisCacheFixture(t testing.TB) (string, string, os.FileInfo, media.Info) {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(dir, "source.wav")
	if err := os.WriteFile(source, []byte("cache fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "cache"), source, file, media.Info{
		Duration: 180 * timeline.Second, Rate: 48000, Channels: 2,
		AudioTrack: 1, AudioTrackID: 3,
	}
}
