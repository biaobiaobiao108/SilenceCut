package media

/*
#include "ffmpeg.h"
*/
import "C"

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"
	"unsafe"

	"silencecut/internal/timeline"
)

type AudioAnalysis struct {
	Info         Info
	Peaks        []timeline.Peak
	PauseWindows []PauseWindow
	Clips        []timeline.Clip
	Automatic    float64
}

const (
	maxWaveformBins = 16 * 1024 * 1024
	maxPauseWindows = 8 * 1024 * 1024
	maxInt64        = int64(^uint64(0) >> 1)
)

func Waveform(ctx context.Context, path string, progress Progress) (Info, []timeline.Peak, error) {
	return WaveformChoice(ctx, path, progress, defaultAudioChoice)
}

func WaveformChoice(ctx context.Context, path string, progress Progress, audio AudioChoice) (Info, []timeline.Peak, error) {
	result, err := analyzeAudio(ctx, path, true, nil, progress, nil, audio)
	return result.Info, result.Peaks, err
}

func Detect(ctx context.Context, path string, settings timeline.Settings, progress Progress) ([]timeline.Clip, error) {
	return DetectChoice(ctx, path, settings, progress, defaultAudioChoice)
}

func DetectChoice(ctx context.Context, path string, settings timeline.Settings, progress Progress, audio AudioChoice) ([]timeline.Clip, error) {
	result, err := analyzeAudio(ctx, path, false, &settings, progress, nil, audio)
	return result.Clips, err
}

// AnalyzeAudio builds the waveform and cuts in one decode. Pause thresholds use
// the completed waveform; the optional preview receives an independent opening copy.
func AnalyzeAudio(ctx context.Context, path string, settings timeline.Settings, progress Progress, preview func(Info, []timeline.Peak)) (AudioAnalysis, error) {
	return AnalyzeAudioChoice(ctx, path, settings, progress, preview, defaultAudioChoice)
}

func AnalyzeAudioChoice(ctx context.Context, path string, settings timeline.Settings, progress Progress, preview func(Info, []timeline.Peak), audio AudioChoice) (AudioAnalysis, error) {
	return analyzeAudio(ctx, path, true, &settings, progress, preview, audio)
}

// ClipsFromPauseWindows resolves threshold changes without decoding the source again.
func ClipsFromPauseWindows(ctx context.Context, info Info, windows []PauseWindow, settings timeline.Settings) ([]timeline.Clip, error) {
	if settings.MinPause <= 0 {
		return nil, errors.New("停顿窗口设置无效")
	}
	limit := sampleIndex(info.Duration, info.Rate)
	if len(windows) == 0 || limit <= 0 {
		return nil, errors.New("停顿窗口数据无效")
	}
	expected := (limit + int64((info.Rate+39)/40) - 1) / int64((info.Rate+39)/40)
	if int64(len(windows)) != expected {
		return nil, errors.New("停顿窗口数量与素材时长不符")
	}
	return clipsFromPauseWindows(ctx, info, limit, slices.Clone(windows), settings)
}

func analyzeAudio(ctx context.Context, path string, waveform bool, settings *timeline.Settings, progress Progress, preview func(Info, []timeline.Peak), audio AudioChoice) (AudioAnalysis, error) {
	started := time.Now()
	token, release, err := mediaCancellation(ctx)
	if err != nil {
		return AudioAnalysis{}, err
	}
	defer release()
	in, info, err := open(ctx, path, C.CUT_AUDIO_ONLY, token, audio)
	if err != nil {
		return AudioAnalysis{}, err
	}
	defer C.cut_close(in)
	limit := sampleIndex(info.Duration, info.Rate)
	if limit <= 0 || info.Rate <= 0 || info.Channels <= 0 ||
		limit > int64(maxWaveformBins)*timeline.PeakSamples {
		return AudioAnalysis{}, errors.New("素材时长或采样率超出波形处理范围")
	}
	if settings != nil && settings.MinPause > 0 {
		windowSize := int64((info.Rate + 39) / 40)
		if (limit+windowSize-1)/windowSize > maxPauseWindows {
			return AudioAnalysis{}, errors.New("素材时长超出停顿分析范围")
		}
	}
	if chunks := parallelAudioChunks(info, limit, preview != nil); len(chunks) > 0 {
		return analyzeAudioParallel(ctx, in, path, token, info, limit, waveform, settings, progress, preview, audio, chunks)
	}

	var peaks []timeline.Peak
	var pauses *pauseDetector
	var quiet *quietDetector
	if settings != nil {
		if settings.MinPause > 0 {
			pauses = newPauseDetector(info, limit)
			if (pauses.limit+int64(pauses.windowSize)-1)/int64(pauses.windowSize) > maxPauseWindows {
				return AudioAnalysis{}, errors.New("素材时长超出停顿分析范围")
			}
		} else {
			quiet = &quietDetector{info: info, limit: limit, threshold: float32(math.Pow(10, settings.Threshold/20))}
		}
	}
	var until int64
	var received bool
	const previewDuration = 30 * timeline.Second
	if info.Duration <= previewDuration {
		preview = nil
	}
	previewSamples := sampleIndex(previewDuration, info.Rate)
	previewBins := int((previewSamples + timeline.PeakSamples - 1) / timeline.PeakSamples)
	err = frames(ctx, in, func(_ C.int, frame *C.CutFrame) (bool, error) {
		if frame.samples == 0 {
			return false, nil
		}
		received = true
		pts := int64(frame.pts)
		if pts < -timeline.Second || pts > info.Duration+timeline.Second {
			return false, errors.New("音轨时间戳超出素材范围")
		}
		start := audioFrameStart(sampleIndex(pts, info.Rate), until, info.Rate)
		samples := int64(frame.samples)
		if samples <= 0 || start > maxInt64-samples {
			return false, errors.New("音轨时间戳无效")
		}
		visibleStart, end, visible := audioFrameWindow(start, samples, until, limit)
		if visible {
			visibleSamples := end - visibleStart
			pcm := unsafe.Slice((*float32)(unsafe.Pointer(frame.audio)), int(samples)*info.Channels)
			pcm = pcm[int(visibleStart-start)*info.Channels:]
			pcm = pcm[:int(visibleSamples)*info.Channels]
			if waveform {
				peaks, err = appendPeaks(peaks, visibleStart, pcm, info.Channels)
				if err != nil {
					return false, err
				}
			}
			if pauses != nil && pauses.cursor < pauses.limit {
				pauses.add(ctx, visibleStart, pcm)
			}
			if quiet != nil {
				quiet.add(visibleStart, pcm)
			}
			until = end
		}
		if preview != nil && until >= previewSamples && time.Since(started) >= 250*time.Millisecond {
			preview(info, slices.Clone(peaks[:previewBins]))
			preview = nil
		}
		done := pauses != nil && pauses.cursor == pauses.limit
		if pauses != nil && !waveform {
			progress(fraction(pauses.cursor, pauses.limit))
		} else {
			progress(fraction(pts, info.Duration))
		}
		if until >= limit {
			progress(1)
			return true, ctx.Err()
		}
		return done && !waveform, ctx.Err()
	})
	result := AudioAnalysis{Info: info, Peaks: peaks}
	if err != nil {
		return result, err
	}
	if !received || waveform && len(peaks) == 0 {
		return result, errors.New("音轨没有可解码的数据")
	}
	if waveform && settings != nil {
		result.Automatic = timeline.AutomaticThreshold(peaks)
	}
	if pauses != nil {
		resolved := *settings
		if waveform {
			resolved.Threshold = result.Automatic
		}
		result.Clips, err = pauses.clips(ctx, resolved)
		result.PauseWindows = pauses.windows
	}
	if quiet != nil {
		result.Clips = quiet.clips(*settings)
	}
	if err := ctx.Err(); err != nil {
		result.Clips = nil
		return result, err
	}
	return result, err
}

func audioFrameWindow(start, samples, until, limit int64) (visibleStart, end int64, visible bool) {
	end = min(limit, start+samples)
	visibleStart = max(start, until)
	if visibleStart >= end {
		return 0, 0, false
	}
	return visibleStart, end, true
}

func appendPeaks(peaks []timeline.Peak, start int64, pcm []float32, channels int) ([]timeline.Peak, error) {
	const width = timeline.PeakSamples
	if channels <= 0 {
		return peaks, errors.New("音轨声道数无效")
	}
	if start < 0 {
		return peaks, errors.New("音轨时间戳为负")
	}
	samples := int64(len(pcm) / channels)
	if samples <= 0 {
		return peaks, nil
	}
	if start > maxInt64-samples {
		return peaks, errors.New("音轨时间戳溢出")
	}
	end := start + int64(len(pcm)/channels)
	last := (end - 1) / width
	if last >= maxWaveformBins {
		return peaks, errors.New("波形点数超出处理范围")
	}
	needed := last + 1 - int64(len(peaks))
	if needed > 0 {
		if needed > maxWaveformBins {
			return peaks, errors.New("波形分配超出处理范围")
		}
		peaks = append(peaks, make([]timeline.Peak, int(needed))...)
	}
	for len(pcm) != 0 {
		count := min(len(pcm), int(width-start%width)*channels)
		peak := &peaks[start/width]
		lowest, highest := float64(0), float64(0)
		for _, sample := range pcm[:count] {
			value := float64(sample) * 32768
			lowest, highest = min(lowest, value), max(highest, value)
		}
		peak.Min = min(peak.Min, int16(max(-32768, min(32767, lowest))))
		peak.Max = max(peak.Max, int16(max(-32768, min(32767, highest))))
		start += int64(count / channels)
		pcm = pcm[count:]
	}
	return peaks, nil
}

type quietDetector struct {
	info          Info
	limit         int64
	threshold     float32
	cursor, quiet int64
	gaps          []timeline.Span
}

func (d *quietDetector) add(start int64, pcm []float32) {
	d.quiet += start - d.cursor
	d.cursor = start
	channels := d.info.Channels
	for at := 0; at < len(pcm); at += channels {
		silent := true
		for _, sample := range pcm[at : at+channels] {
			if !(sample > -d.threshold && sample < d.threshold) {
				silent = false
				break
			}
		}
		if silent {
			d.quiet++
		} else if d.quiet > 0 {
			d.finishQuiet(d.time(d.cursor))
		}
		d.cursor++
	}
}

func (d *quietDetector) clips(settings timeline.Settings) []timeline.Clip {
	return timeline.Filter(d.info.Duration, d.silence(), settings)
}

func (d *quietDetector) silence() []timeline.Span {
	end := max(d.cursor, d.limit)
	d.quiet += end - d.cursor
	d.cursor = end
	d.finishQuiet(d.time(end))
	return d.gaps
}

func (d *quietDetector) finishQuiet(end int64) {
	if d.quiet >= int64((d.info.Rate+9)/10) {
		d.gaps = appendGap(d.gaps, d.time(d.cursor-d.quiet), end, d.info.Duration)
	}
	d.quiet = 0
}

func (d *quietDetector) time(sample int64) int64 {
	rate := int64(d.info.Rate)
	return (sample*timeline.Second + rate/2) / rate
}
