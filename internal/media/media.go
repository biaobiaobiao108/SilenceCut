package media

/*
#cgo LDFLAGS: -lavfilter -lavformat -lavcodec -lswscale -lswresample -lavutil
#include <stdlib.h>
#include <libavutil/log.h>
#include "ffmpeg.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"silencecut/internal/timeline"
)

type Info struct {
	Duration        int64
	Rate, Channels  int
	Video           bool
	Width, Height   int
	AudioTrack      int
	AudioTrackID    int64
	AudioDefault    bool
	hardwareDecoder bool
}

type AudioChoice struct {
	Track int
	ID    int64
	First bool
}

var defaultAudioChoice = AudioChoice{Track: -1}

func AudioChoiceFor(info Info) AudioChoice {
	if info.Duration == 0 {
		return defaultAudioChoice
	}
	return AudioChoice{Track: info.AudioTrack, ID: info.AudioTrackID}
}

func FirstAudioChoice() AudioChoice {
	return AudioChoice{Track: -1, First: true}
}

type Progress func(float64)

var ffmpegDebug = os.Getenv("SILENCECUT_FFMPEG_DEBUG") == "1"

const maxAudioRate = 1_000_000

type sourceIdentity struct {
	file os.FileInfo
}

func newSourceIdentity(path string) (sourceIdentity, error) {
	file, err := os.Stat(path)
	if err != nil {
		return sourceIdentity{}, err
	}
	if !file.Mode().IsRegular() {
		return sourceIdentity{}, errors.New("请选择本地音视频文件")
	}
	return sourceIdentity{file: file}, nil
}

func (s sourceIdentity) verify(path string) error {
	file, err := os.Stat(path)
	if err != nil {
		return err
	}
	if s.file == nil || !os.SameFile(s.file, file) || s.file.Size() != file.Size() || !s.file.ModTime().Equal(file.ModTime()) {
		return errors.New("素材在读取期间已改变，请重新过滤")
	}
	return nil
}

func sameMediaClock(a, b Info) bool {
	return a.Duration == b.Duration && a.Rate == b.Rate && a.Channels == b.Channels &&
		a.Video == b.Video && a.Width == b.Width && a.Height == b.Height &&
		a.AudioTrack == b.AudioTrack && a.AudioTrackID == b.AudioTrackID
}

func init() {
	level := C.int(C.AV_LOG_ERROR)
	if ffmpegDebug {
		level = C.AV_LOG_VERBOSE
	}
	C.av_log_set_level(level)
}

func avError(action string, code C.int) error {
	var buf [256]C.char
	C.cut_error(code, &buf[0], C.int(len(buf)))
	return fmt.Errorf("%s（%s）", action, C.GoString(&buf[0]))
}

func mediaCancellation(ctx context.Context) (*C.CutCancel, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if ctx.Done() == nil {
		return nil, func() {}, nil
	}
	token := C.cut_cancel_new()
	if token == nil {
		return nil, nil, errors.New("无法初始化媒体任务")
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		C.cut_cancel_set(token)
		close(done)
	})
	return token, func() {
		if !stop() {
			<-done
		}
		C.cut_cancel_free(token)
	}, nil
}

func open(ctx context.Context, path string, mode C.int, token *C.CutCancel, audio AudioChoice) (*C.CutInput, Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, Info{}, err
	}
	stat, err := os.Stat(path)
	if err != nil {
		return nil, Info{}, err
	}
	if !stat.Mode().IsRegular() {
		return nil, Info{}, errors.New("请选择本地音视频文件")
	}
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	var metadata C.CutInfo
	var code C.int
	input := C.cut_open(name, mode, token, &metadata, C.int(audio.Track), C.int64_t(audio.ID),
		boolInt(audio.First), &code)
	if err := ctx.Err(); err != nil {
		C.cut_close(input)
		return nil, Info{}, err
	}
	if input == nil {
		return nil, Info{}, avError("无法读取素材", code)
	}
	info := Info{
		Duration: int64(metadata.duration), Rate: int(metadata.rate), Channels: int(metadata.channels),
		Video: metadata.video != 0, Width: int(metadata.width), Height: int(metadata.height),
		AudioTrack: int(metadata.audio_track), AudioTrackID: int64(metadata.audio_track_id),
		AudioDefault:    metadata.audio_default != 0,
		hardwareDecoder: metadata.hardware_decoder != 0,
	}
	if info.Duration <= 0 || info.Rate <= 0 || info.Rate > maxAudioRate || info.Channels <= 0 || info.Channels > 64 {
		C.cut_close(input)
		return nil, Info{}, errors.New("音轨元数据无效")
	}
	return input, info, nil
}

func boolInt(value bool) C.int {
	if value {
		return 1
	}
	return 0
}

func appendGap(gaps []timeline.Span, start, end, duration int64) []timeline.Span {
	start, end = max(0, start), min(duration, end)
	if end <= start {
		return gaps
	}
	if n := len(gaps); n > 0 && gaps[n-1].End >= start {
		gaps[n-1].End = max(gaps[n-1].End, end)
		return gaps
	}
	return append(gaps, timeline.Span{Start: start, End: end})
}

func frames(ctx context.Context, in *C.CutInput, process func(C.int, *C.CutFrame) (bool, error)) error {
	var frame C.CutFrame
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		frame = C.CutFrame{}
		kind := C.cut_next(in, &frame)
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case kind < 0:
			if frame.seek_error != 0 {
				return errGapSeek
			}
			return pipelineError("解码失败", kind, frame.video_error)
		case kind == 0:
			return nil
		}
		if stop, err := process(kind, &frame); stop || err != nil {
			return err
		}
	}
}

func Extension(info Info) string {
	if info.Video {
		return ".mp4"
	}
	return ".wav"
}

// Export writes to a temporary file in the destination directory and publishes only a closed muxer.
func Export(ctx context.Context, source, dir, base string, spans []timeline.Span, progress Progress) (string, error) {
	return ExportChoice(ctx, source, dir, base, spans, progress, defaultAudioChoice)
}

func ExportChoice(ctx context.Context, source, dir, base string, spans []timeline.Span, progress Progress, audio AudioChoice) (string, error) {
	software := os.Getenv("SILENCECUT_VIDEO_ACCELERATION") == "software"
	return export(ctx, source, dir, base, spans, software, true, progress, audio)
}

// ExportChoiceChecked requires the source to remain the file used for editing.
func ExportChoiceChecked(ctx context.Context, source, dir, base string, spans []timeline.Span, progress Progress, audio AudioChoice, expected os.FileInfo) (string, error) {
	if expected == nil {
		return "", errors.New("素材身份未知，请重新过滤")
	}
	software := os.Getenv("SILENCECUT_VIDEO_ACCELERATION") == "software"
	return exportWithSource(ctx, source, dir, base, spans, software, true, progress, audio, expected)
}

type videoPipelineError struct {
	error
	decode bool
}

func pipelineError(action string, code, video C.int) error {
	err := avError(action, code)
	if video != 0 {
		return videoPipelineError{err, video == C.CUT_VIDEO_DECODE_ERROR}
	}
	return err
}

var errGapSeek = errors.New("定位后无法恢复完整的音视频区间")

func export(ctx context.Context, source, dir, base string, spans []timeline.Span, software, skipGaps bool, progress Progress, audio AudioChoice) (string, error) {
	return exportWithSource(ctx, source, dir, base, spans, software, skipGaps, progress, audio, nil)
}

func exportWithSource(ctx context.Context, source, dir, base string, spans []timeline.Span, software, skipGaps bool, progress Progress, audio AudioChoice, expected os.FileInfo) (string, error) {
	token, release, err := mediaCancellation(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	if len(spans) == 0 {
		return "", errors.New("没有要导出的区间")
	}
	identity := sourceIdentity{file: expected}
	if expected == nil {
		identity, err = newSourceIdentity(source)
		if err != nil {
			return "", err
		}
	}
	if err := identity.verify(source); err != nil {
		if expected != nil {
			return "", fmt.Errorf("素材已改变，请先重新过滤: %w", err)
		}
		return "", err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	mode := C.int(C.CUT_DIRECT)
	if software {
		mode = C.CUT_SOFTWARE
	}
	in, info, err := open(ctx, source, mode, token, audio)
	if err != nil {
		return "", err
	}
	defer func() { C.cut_close(in) }()
	if err := identity.verify(source); err != nil {
		return "", err
	}
	var previous int64
	audioRanges := make([]outputSpan, 0, len(spans))
	videoRanges := make([]outputSpan, 0, len(spans))
	var duration int64
	var hasAudioSamples bool
	for _, span := range spans {
		if span.Start < previous || span.End <= span.Start || span.End > info.Duration {
			return "", errors.New("区间超出素材范围，请重新导入")
		}
		videoRanges = append(videoRanges, outputSpan{span.Start, span.End, duration, span.End - span.Start})
		start, end := sampleIndex(span.Start, info.Rate), sampleIndex(span.End, info.Rate)
		outputStart := sampleIndex(duration, info.Rate)
		duration += span.End - span.Start
		length := sampleIndex(duration, info.Rate) - outputStart
		hasAudioSamples = hasAudioSamples || end > start && length > 0
		audioRanges = append(audioRanges, outputSpan{start, end, outputStart, length})
		previous = span.End
	}
	if !hasAudioSamples {
		return "", errors.New("导出区间太短，没有完整的音频样本")
	}

	ext := Extension(info)
	temp, err := os.CreateTemp(dir, ".silencecut-*"+ext)
	if err != nil {
		return "", err
	}
	path := temp.Name()
	defer os.Remove(path)
	if err := temp.Close(); err != nil {
		return "", err
	}
	reported := -1.0
	report := func(value float64) {
		if value > reported {
			reported = value
			progress(value)
		}
	}
	for {
		if mode >= C.CUT_HARDWARE && !info.hardwareDecoder {
			// The current attempt already uses software decoding and hardware encoding.
			mode = C.CUT_HARDWARE_ENCODER
		}
		err = encode(ctx, in, info, path, skipGaps, audioRanges, videoRanges, report)
		C.cut_close(in)
		in = nil
		if err == nil {
			break
		}
		if canceled := ctx.Err(); canceled != nil {
			return "", canceled
		}
		cause := err
		nextMode, nextSkip, retryErr := nextExportMode(err, info, int32(mode), skipGaps)
		if retryErr != nil {
			return "", retryErr
		}
		mode, skipGaps = C.int(nextMode), nextSkip
		if ffmpegDebug {
			fmt.Fprintf(os.Stderr, "SilenceCut export retry: mode=%d indexed-seek=%t cause=%v\n", mode, skipGaps, cause)
		}
		var retryInfo Info
		if err := identity.verify(source); err != nil {
			return "", err
		}
		in, retryInfo, err = open(ctx, source, mode, token, audio)
		if err != nil {
			return "", err
		}
		if err := identity.verify(source); err != nil {
			C.cut_close(in)
			in = nil
			return "", err
		}
		if !sameMediaClock(info, retryInfo) {
			C.cut_close(in)
			in = nil
			return "", errors.New("素材在导出重试前已改变，请重新过滤")
		}
		info.hardwareDecoder = retryInfo.hardwareDecoder
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := identity.verify(source); err != nil {
		return "", err
	}
	for index := 1; ; index++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		name := base
		if index > 1 {
			name = fmt.Sprintf("%s (%d)", base, index)
		}
		final := filepath.Join(dir, name+ext)
		err := publish(path, final)
		if !errors.Is(err, os.ErrExist) {
			return final, err
		}
	}
}

func nextExportMode(err error, info Info, mode int32, skipGaps bool) (int32, bool, error) {
	if errors.Is(err, errGapSeek) {
		if !skipGaps {
			return mode, skipGaps, err
		}
		return mode, false, nil
	}
	var videoError videoPipelineError
	if !info.Video || mode == C.CUT_SOFTWARE || !errors.As(err, &videoError) {
		return mode, skipGaps, err
	}
	if videoError.decode && mode >= C.CUT_HARDWARE {
		return C.CUT_HARDWARE_ENCODER, skipGaps, nil
	}
	return mode - 1, skipGaps, nil
}

type outputSpan struct {
	start, end, output, length int64
}

func encode(ctx context.Context, in *C.CutInput, info Info, path string, skipGaps bool, audioRanges, videoRanges []outputSpan, progress Progress) error {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	var code, videoError C.int
	tail := videoRanges[len(videoRanges)-1]
	out := C.cut_create(in, name, C.int64_t(tail.output+tail.length), &code, &videoError)
	if out == nil {
		return pipelineError("无法创建导出文件", code, videoError)
	}
	defer C.cut_discard(out)
	first, last := videoRanges[0].start, videoRanges[len(videoRanges)-1].end
	audio, video := audioWriter{ctx: ctx, out: out, ranges: audioRanges, channels: info.Channels}, 0
	var pictureTime int64
	var hasPicture bool
	var jumps, decodedVideo int
	var checkAudio, checkVideo bool
	var audioEnd int64
	lastChecked := -1
	trySkip := func(after int64) error {
		if !skipGaps || !info.Video || audio.index != video || video >= len(videoRanges) ||
			video == lastChecked || audio.written != 0 || checkAudio || checkVideo {
			return nil
		}
		lastChecked = video
		next := videoRanges[video].start
		var initial C.int
		if video == 0 {
			initial = 1
		}
		code := C.cut_skip_gap(in, C.int64_t(after), C.int64_t(next), initial)
		if code < 0 {
			return fmt.Errorf("%w（%v）", errGapSeek, avError("素材定位失败", code))
		}
		if code > 0 {
			jumps++
			audioEnd = -1
			checkAudio, checkVideo, hasPicture = true, true, false
		}
		return nil
	}
	if err := trySkip(0); err != nil {
		return err
	}
	draw := func(end int64) error {
		for video < len(videoRanges) && videoRanges[video].start < end {
			span := videoRanges[video]
			start, stop := max(pictureTime, span.start), min(end, span.end)
			if stop > start {
				if err := ctx.Err(); err != nil {
					return err
				}
				if code := C.cut_video(out, in, C.int64_t(span.output+start-span.start), C.int64_t(stop-start), &videoError); code < 0 {
					return pipelineError("视频编码失败", code, videoError)
				}
			}
			if end < span.end {
				break
			}
			video++
		}
		return nil
	}
	started := time.Now()
	reportAt := time.Time{}
	var scannedThrough int64
	err := frames(ctx, in, func(kind C.int, frame *C.CutFrame) (bool, error) {
		pts := int64(frame.pts)
		scannedThrough = max(scannedThrough, pts)
		if kind == 1 {
			if frame.samples == 0 {
				return false, nil
			}
			start := sampleIndex(pts, info.Rate)
			if audioEnd >= 0 {
				start = audioFrameStart(start, audioEnd, info.Rate)
			}
			if checkAudio {
				if start > audioRanges[lastChecked].start {
					return false, errGapSeek
				}
				checkAudio = false
			}
			audioEnd = max(audioEnd, start+int64(frame.samples))
			if err := audio.write(start, frame); err != nil {
				return false, err
			}
		} else {
			decodedVideo++
			if checkVideo {
				if pts > videoRanges[lastChecked].start {
					return false, errGapSeek
				}
				checkVideo = false
			}
			if hasPicture {
				if pts <= pictureTime {
					return false, nil
				}
				if err := draw(pts); err != nil {
					return false, err
				}
			}
			if code := C.cut_hold_video(in); code < 0 {
				return false, avError("读取视频画面失败", code)
			}
			if hasPicture {
				pictureTime = pts
			} else {
				pictureTime, hasPicture = min(pts, videoRanges[video].start), true
			}
		}
		if err := trySkip(scannedThrough); err != nil {
			return false, err
		}
		if time.Since(reportAt) > 75*time.Millisecond {
			progress(min(.99, fraction(pts-first, last-first)))
			reportAt = time.Now()
		}
		return audio.index == len(audioRanges) && (!info.Video || video == len(videoRanges)), nil
	})
	if err != nil {
		var videoError videoPipelineError
		if errors.As(err, &videoError) && (checkAudio || checkVideo) {
			return fmt.Errorf("%w（%v）", errGapSeek, err)
		}
		return err
	}
	if checkAudio || checkVideo {
		return errGapSeek
	}
	if info.Video {
		if !hasPicture {
			return errors.New("视频没有可用的画面")
		}
		if err := draw(last); err != nil {
			return err
		}
	}
	for audio.index < len(audioRanges) {
		if err := audio.advance(); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	videoError = 0
	if code := C.cut_finish(out, &videoError); code < 0 {
		return pipelineError("无法写入导出文件", code, videoError)
	}
	if ffmpegDebug && info.Video {
		fmt.Fprintf(os.Stderr, "SilenceCut export complete: seeks=%d decoded-video-frames=%d elapsed=%s\n",
			jumps, decodedVideo, time.Since(started).Round(time.Millisecond))
	}
	progress(1)
	return nil
}

type audioWriter struct {
	ctx      context.Context
	out      *C.CutOutput
	ranges   []outputSpan
	channels int
	index    int
	written  int64
}

func (a *audioWriter) write(start int64, frame *C.CutFrame) error {
	end := start + int64(frame.samples)
	for a.index < len(a.ranges) {
		span := a.ranges[a.index]
		if end <= span.start {
			break
		}
		from := max(start, span.start+a.written)
		to := min(end, span.end, span.start+span.length)
		if from < to {
			if err := a.silence(from - span.start - a.written); err != nil {
				return err
			}
			data := (*C.float)(unsafe.Add(unsafe.Pointer(frame.audio), (from-start)*int64(a.channels)*4))
			if code := C.cut_audio(a.out, data, C.int(to-from)); code < 0 {
				return avError("音频编码失败", code)
			}
			a.written += to - from
		}
		if end < span.end {
			break
		}
		if err := a.advance(); err != nil {
			return err
		}
	}
	return nil
}

func (a *audioWriter) silence(samples int64) error {
	for samples > 0 {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		n := min(samples, 32768)
		if code := C.cut_audio(a.out, nil, C.int(n)); code < 0 {
			return avError("无法补齐音频", code)
		}
		samples -= n
		a.written += n
	}
	return nil
}

func (a *audioWriter) advance() error {
	if err := a.silence(a.ranges[a.index].length - a.written); err != nil {
		return err
	}
	a.index++
	a.written = 0
	return nil
}

func sampleIndex(us int64, rate int) int64 {
	return int64(math.Round(float64(us) * float64(rate) / float64(timeline.Second)))
}

func audioFrameStart(start, previousEnd int64, rate int) int64 {
	// Some containers round packet timestamps to milliseconds.
	if max(start-previousEnd, previousEnd-start) <= int64((rate+999)/1000) {
		return previousEnd
	}
	return start
}

func fraction(done, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return max(0, min(1, float64(done)/float64(total)))
}
