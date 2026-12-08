package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

func runInstallSmoke(projectPath, outputDir string) error {
	doc, _, err := readProjectVersion(projectPath)
	if err != nil {
		return fmt.Errorf("读取安装测试项目: %w", err)
	}
	if doc.OriginalPreview {
		return fmt.Errorf("安装测试项目不应保存原始试听模式")
	}
	if err := os.MkdirAll(outputDir, 0700); err != nil {
		return err
	}
	ctx := context.Background()
	for _, saved := range doc.Assets {
		source := filepath.FromSlash(saved.Path)
		if !filepath.IsAbs(source) {
			source = filepath.Join(filepath.Dir(projectPath), source)
		}
		before, err := os.Stat(source)
		if err != nil {
			return err
		}
		if saved.Source != (sourceStamp{}) && stampOf(before) != saved.Source {
			return fmt.Errorf("安装测试素材已改变 · %s", source)
		}
		choice := media.AudioChoiceFor(saved.Info)
		info, _, err := media.WaveformChoice(ctx, source, func(float64) {}, choice)
		if err != nil {
			return fmt.Errorf("读取安装测试波形 · %s: %w", filepath.Base(source), err)
		}
		if !validProjectClips(saved.Clips, info.Duration) {
			return fmt.Errorf("安装测试项目切点与素材不一致 · %s", filepath.Base(source))
		}
		decoder, err := media.OpenAudioContextChoice(ctx, source, choice)
		if err != nil {
			return fmt.Errorf("打开安装测试试听 · %s: %w", filepath.Base(source), err)
		}
		pcm := make([]float32, 4096)
		n, readErr := decoder.Read(pcm)
		decoder.Close()
		if readErr != nil || n == 0 {
			return fmt.Errorf("安装测试试听没有解码样本 · %s: %w", filepath.Base(source), readErr)
		}
		if info.Video {
			video, err := media.OpenVideoPreview(ctx, source, choice)
			if err != nil {
				return fmt.Errorf("打开安装测试视频试听 · %s: %w", filepath.Base(source), err)
			}
			_, frame, frameErr := video.Next()
			video.Close()
			if frameErr != nil {
				return fmt.Errorf("安装测试视频试听解码失败 · %s: %w", filepath.Base(source), frameErr)
			}
			if frame == nil {
				return fmt.Errorf("安装测试视频试听没有画面 · %s", filepath.Base(source))
			}
		}
		spans := timeline.Kept(saved.Clips)
		if len(spans) == 0 {
			return fmt.Errorf("安装测试素材没有可导出区间 · %s", filepath.Base(source))
		}
		base := filepath.Base(source)
		base = base[:len(base)-len(filepath.Ext(base))]
		exported, err := media.ExportChoice(ctx, source, outputDir, base, spans, func(float64) {}, choice)
		if err != nil {
			return fmt.Errorf("安装测试导出 · %s: %w", filepath.Base(source), err)
		}
		rendered, _, err := media.WaveformChoice(ctx, exported, func(float64) {}, media.AudioChoice{Track: -1})
		if err != nil {
			return fmt.Errorf("读取安装测试导出文件 · %s: %w", filepath.Base(exported), err)
		}
		var retained int64
		for _, span := range spans {
			retained += span.End - span.Start
		}
		if rendered.Duration <= 0 || rendered.Duration < retained-50_000 ||
			rendered.Duration > retained+50_000 {
			return fmt.Errorf("安装测试导出时长 %s，期望 %s", time.Duration(rendered.Duration)*time.Microsecond,
				time.Duration(retained)*time.Microsecond)
		}
	}
	return nil
}
