package main

import (
	"os"
	"path/filepath"
	"testing"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func TestInstallSmokeExportsVideo(t *testing.T) {
	source, err := filepath.Abs(filepath.Join("scripts", "fixtures", "smoke.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	audio := media.AudioChoice{Track: 1, ID: 2}
	info, _, err := media.WaveformChoice(t.Context(), source, func(float64) {}, audio)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	clips := []timeline.Clip{
		{Span: timeline.Span{Start: 0, End: 800_000}, Keep: true},
		{Span: timeline.Span{Start: 800_000, End: 1_200_000}, Keep: false},
		{Span: timeline.Span{Start: 1_200_000, End: info.Duration}, Keep: true},
	}
	dir := t.TempDir()
	projectPath := filepath.Join(dir, "smoke.silencecut")
	settings := timeline.Settings{Threshold: -40}
	if err := writeProject(projectPath, projectDocument{
		Version: projectVersion,
		Assets: []projectAsset{{
			Path: source, Source: stampOf(file), Info: info, Automatic: -40,
			Settings: settings, Filtered: clips, Clips: clips,
		}},
		Preset: "中等", Level: "-40", Before: "0.10", After: "0.10",
		Selected: 0, ViewLength: info.Duration,
	}); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "output")
	if err := runInstallSmoke(projectPath, output); err != nil {
		t.Fatal(err)
	}
	exported := filepath.Join(output, "smoke.mp4")
	if info, err := os.Stat(exported); err != nil || info.Size() <= 44 {
		t.Fatalf("video export = %+v, %v", info, err)
	}
}
