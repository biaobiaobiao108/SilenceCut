package media

/*
#include "ffmpeg.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"

	"silencecut/internal/timeline"
)

const (
	analysisPreviewAfter = 30 * timeline.Second
)

var analysisParallelAfter = 30 * timeline.Second

type audioChunkSpec struct {
	index, start, end int64
}

type audioChunkResult struct {
	spec     audioChunkSpec
	peaks    []timeline.Peak
	peakBase int64
	windows  []PauseWindow
	gaps     []timeline.Span
	received bool
	err      error
}

type analysisProgress struct {
	report Progress
	total  int64
	done   atomic.Int64
	mu     sync.Mutex
	last   float64
}

func (p *analysisProgress) add(samples int64) {
	if p == nil || p.report == nil {
		return
	}
	p.publish(fraction(p.done.Add(samples), p.total))
}

func (p *analysisProgress) set(done int64) {
	if p == nil || p.report == nil {
		return
	}
	p.publish(fraction(done, p.total))
}

func (p *analysisProgress) publish(value float64) {
	value = max(0, min(1, value))
	p.mu.Lock()
	defer p.mu.Unlock()
	if value != 1 && value-p.last < .005 {
		return
	}
	p.last = max(p.last, value)
	p.report(value)
}

func parallelAudioChunks(info Info, limit int64, preview bool) []audioChunkSpec {
	// Two chunks per core balance unequal seek/decode costs without capping
	// larger machines at the worker count tuned on a small one.
	workers := 2 * runtime.GOMAXPROCS(0)
	windowSize := int64((info.Rate + 39) / 40)
	if workers <= 1 || info.Duration < analysisParallelAfter || windowSize <= 0 {
		return nil
	}
	// Keep pause windows and waveform bins whole at every chunk boundary.
	alignment := lcm(windowSize, timeline.PeakSamples)
	if alignment <= 0 {
		return nil
	}
	units := (limit + alignment - 1) / alignment
	if units < int64(workers*4) {
		return nil
	}
	first := int64(0)
	parts := workers
	if preview && info.Duration > analysisPreviewAfter {
		previewSamples := sampleIndex(analysisPreviewAfter, info.Rate)
		first = (previewSamples + alignment - 1) / alignment
		if first > 0 && first < units {
			parts--
		} else {
			first = 0
		}
	}
	var chunks []audioChunkSpec
	appendRange := func(from, to int64) {
		if from >= to {
			return
		}
		start, end := from*alignment, min(limit, to*alignment)
		if start < end {
			chunks = append(chunks, audioChunkSpec{index: int64(len(chunks)), start: start, end: end})
		}
	}
	if first > 0 {
		appendRange(0, first)
	}
	from := first
	for i := int64(0); i < int64(parts); i++ {
		to := from + (units-from)/(int64(parts)-i)
		appendRange(from, to)
		from = to
	}
	if len(chunks) < 2 {
		return nil
	}
	return chunks
}

func lcm(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	left, right := a, b
	for right != 0 {
		left, right = right, left%right
	}
	return a / left * b
}

func analyzeAudioParallel(ctx context.Context, first *C.CutInput, path string, token *C.CutCancel, info Info, limit int64, waveform bool, settings *timeline.Settings, progress Progress, preview func(Info, []timeline.Peak), audio AudioChoice, chunks []audioChunkSpec) (AudioAnalysis, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reporter := &analysisProgress{report: progress, total: limit}
	results := make([]audioChunkResult, len(chunks))
	ready := make(chan int, len(chunks))
	var wg sync.WaitGroup
	var failed atomic.Bool
	fail := func() {
		failed.Store(true)
		C.cut_cancel_set(token)
		cancel()
	}
	for i, spec := range chunks {
		wg.Add(1)
		go func(i int, spec audioChunkSpec) {
			defer wg.Done()
			defer func() { ready <- i }()
			in := first
			closeInput := false
			if i != 0 {
				var err error
				in, _, err = open(runCtx, path, C.CUT_AUDIO_ONLY, token, audio)
				if err != nil {
					results[i] = audioChunkResult{spec: spec, err: err}
					fail()
					return
				}
				closeInput = true
			}
			if closeInput {
				defer C.cut_close(in)
			}
			results[i] = analyzeAudioChunk(runCtx, in, info, spec, waveform, settings, reporter)
			if results[i].err != nil {
				fail()
			}
		}(i, spec)
	}
	for range chunks {
		i := <-ready
		if i == 0 && preview != nil && results[0].err == nil {
			bins := int((sampleIndex(analysisPreviewAfter, info.Rate) + timeline.PeakSamples - 1) / timeline.PeakSamples)
			if bins > 0 && bins <= len(results[0].peaks) {
				preview(info, slices.Clone(results[0].peaks[:bins]))
			}
			preview = nil
		}
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return AudioAnalysis{Info: info}, err
	}
	for _, result := range results {
		if result.err != nil && !errors.Is(result.err, context.Canceled) {
			return AudioAnalysis{Info: info}, result.err
		}
	}
	if failed.Load() {
		return AudioAnalysis{Info: info}, fmt.Errorf("音频分析未完成")
	}
	result, err := mergeAudioChunks(ctx, info, limit, waveform, settings, results)
	if err != nil {
		return AudioAnalysis{Info: info}, err
	}
	reporter.set(limit)
	return result, nil
}

func analyzeAudioChunk(ctx context.Context, in *C.CutInput, info Info, spec audioChunkSpec, waveform bool, settings *timeline.Settings, progress *analysisProgress) audioChunkResult {
	result := audioChunkResult{spec: spec}
	if spec.start > 0 {
		// Seek one alignment unit early: container timestamps can land up to
		// a priming frame after the requested sample, and frames before
		// spec.start are clipped by audioFrameWindow below.
		windowSize := int64((info.Rate + 39) / 40)
		seekFrom := max(0, spec.start-lcm(windowSize, timeline.PeakSamples))
		position := seekFrom * timeline.Second / int64(info.Rate)
		if C.cut_seek_audio(in, C.int64_t(position)) < 0 {
			result.err = errors.New("音频分片定位失败")
			return result
		}
	}
	var pauses *pauseDetector
	var quiet *quietDetector
	if settings != nil {
		if settings.MinPause > 0 {
			pauses = newPauseDetector(info, spec.end)
			pauses.cursor = spec.start
		} else {
			quiet = &quietDetector{info: info, limit: spec.end, threshold: float32(math.Pow(10, settings.Threshold/20))}
			quiet.cursor = spec.start
		}
	}
	var until int64 = spec.start
	var frame C.CutFrame
	var received bool
	result.peakBase = spec.start / timeline.PeakSamples
	for {
		if err := ctx.Err(); err != nil {
			result.err = err
			return result
		}
		frame = C.CutFrame{}
		kind := C.cut_next(in, &frame)
		if err := ctx.Err(); err != nil {
			result.err = err
			return result
		}
		if kind < 0 {
			if frame.seek_error != 0 {
				result.err = errGapSeek
			} else {
				result.err = pipelineError("解码失败", kind, frame.video_error)
			}
			return result
		}
		if kind == 0 {
			break
		}
		if frame.samples == 0 {
			continue
		}
		received = true
		pts := int64(frame.pts)
		if pts < -timeline.Second || pts > info.Duration+timeline.Second {
			result.err = errors.New("音轨时间戳超出素材范围")
			return result
		}
		samples := int64(frame.samples)
		start := audioFrameStart(sampleIndex(pts, info.Rate), until, info.Rate)
		if samples <= 0 || start > maxInt64-samples {
			result.err = errors.New("音轨时间戳无效")
			return result
		}
		visibleStart, end, visible := audioFrameWindow(start, samples, until, spec.end)
		if visible {
			visibleSamples := end - visibleStart
			pcm := unsafe.Slice((*float32)(unsafe.Pointer(frame.audio)), int(samples)*info.Channels)
			pcm = pcm[int(visibleStart-start)*info.Channels:]
			pcm = pcm[:int(visibleSamples)*info.Channels]
			if waveform {
				base := result.peakBase * timeline.PeakSamples
				result.peaks, result.err = appendPeaks(result.peaks, visibleStart-base, pcm, info.Channels)
				if result.err != nil {
					return result
				}
			}
			if pauses != nil && pauses.cursor < pauses.limit {
				pauses.add(ctx, visibleStart, pcm)
			}
			if quiet != nil {
				quiet.add(visibleStart, pcm)
			}
			progress.add(end - until)
			until = end
		}
		if until >= spec.end {
			break
		}
	}
	if !received {
		result.err = errors.New("音轨没有可解码的数据")
		return result
	}
	if pauses != nil {
		pauses.consume(ctx, pauses.limit-pauses.cursor, nil)
		result.windows = pauses.windows
	}
	if quiet != nil {
		result.gaps = quiet.silence()
	}
	result.received = received
	return result
}

func mergeAudioChunks(ctx context.Context, info Info, limit int64, waveform bool, settings *timeline.Settings, results []audioChunkResult) (AudioAnalysis, error) {
	result := AudioAnalysis{Info: info}
	var maxBin int64
	for _, chunk := range results {
		if chunk.err != nil {
			return result, chunk.err
		}
		if len(chunk.peaks) > 0 {
			maxBin = max(maxBin, chunk.peakBase+int64(len(chunk.peaks)))
		}
	}
	if waveform {
		result.Peaks = make([]timeline.Peak, int(maxBin))
	}
	var gaps []timeline.Span
	for _, chunk := range results {
		for i, peak := range chunk.peaks {
			at := chunk.peakBase + int64(i)
			result.Peaks[at].Min = min(result.Peaks[at].Min, peak.Min)
			result.Peaks[at].Max = max(result.Peaks[at].Max, peak.Max)
		}
		result.PauseWindows = append(result.PauseWindows, chunk.windows...)
		for _, gap := range chunk.gaps {
			gaps = appendGap(gaps, gap.Start, gap.End, info.Duration)
		}
	}
	if waveform && settings != nil {
		result.Automatic = timeline.AutomaticThreshold(result.Peaks)
	}
	if settings != nil {
		resolved := *settings
		if waveform && settings.MinPause > 0 {
			resolved.Threshold = result.Automatic
		}
		switch {
		case settings.MinPause > 0:
			var err error
			result.Clips, err = clipsFromPauseWindows(ctx, info, limit, result.PauseWindows, resolved)
			if err != nil {
				return result, err
			}
		default:
			result.Clips = timeline.Filter(info.Duration, gaps, resolved)
		}
	}
	return result, nil
}

func clipsFromPauseWindows(ctx context.Context, info Info, limit int64, windows []PauseWindow, settings timeline.Settings) ([]timeline.Clip, error) {
	d := newPauseDetector(info, limit)
	d.windows, d.cursor = windows, limit
	return d.clips(ctx, settings)
}
