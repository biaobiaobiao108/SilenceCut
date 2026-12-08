package media

/*
#include "ffmpeg.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"unsafe"
)

// VideoPreviewDecoder decodes source-clock video frames in presentation order.
// Its methods must be called by one goroutine; cancellation interrupts decoding.
type VideoPreviewDecoder struct {
	ctx           context.Context
	path          string
	audio         AudioChoice
	identity      sourceIdentity
	token         *C.CutCancel
	in            *C.CutInput
	release       func()
	width, height int
	rotation      int
	hardware      bool
	position      int64
}

func OpenVideoPreview(ctx context.Context, path string, audio AudioChoice) (*VideoPreviewDecoder, error) {
	token, release, err := mediaCancellation(ctx)
	if err != nil {
		return nil, err
	}
	identity, err := newSourceIdentity(path)
	if err != nil {
		release()
		return nil, err
	}
	mode := C.int(C.CUT_PREVIEW_HARDWARE)
	if os.Getenv("SILENCECUT_VIDEO_ACCELERATION") == "software" {
		mode = C.CUT_PREVIEW
	}
	in, info, err := open(ctx, path, mode, token, audio)
	if err != nil && mode == C.CUT_PREVIEW_HARDWARE && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "SilenceCut preview hardware fallback: %v\n", err)
		in, info, err = open(ctx, path, C.CUT_PREVIEW, token, audio)
	}
	if err != nil {
		release()
		return nil, err
	}
	if !info.Video || info.Width <= 0 || info.Height <= 0 {
		C.cut_close(in)
		release()
		return nil, errors.New("素材没有可播放的视频画面")
	}
	if err := identity.verify(path); err != nil {
		C.cut_close(in)
		release()
		return nil, err
	}
	var num, den C.int
	C.cut_preview_aspect(in, &num, &den)
	widthFloat, heightFloat := float64(info.Width)*float64(num)/float64(den), float64(info.Height)
	scale := min(1, 960/max(widthFloat, heightFloat))
	width, height := max(1, int(math.Round(widthFloat*scale))), max(1, int(math.Round(heightFloat*scale)))
	return &VideoPreviewDecoder{ctx: ctx, path: path, audio: audio, identity: identity, token: token, in: in, release: release, width: width, height: height, rotation: int(C.cut_preview_rotation(in)), hardware: info.hardwareDecoder}, nil
}

func (d *VideoPreviewDecoder) SeekTime(position int64) error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	position = max(0, position)
	if code := C.cut_seek_video(d.in, C.int64_t(position)); code < 0 {
		if err := d.fallback(position, avError("视频预览定位失败", code)); err != nil {
			return err
		}
	}
	d.position = position - 1
	return nil
}

func (d *VideoPreviewDecoder) fallback(position int64, cause error) error {
	if !d.hardware || d.ctx.Err() != nil {
		return cause
	}
	if err := d.identity.verify(d.path); err != nil {
		return err
	}
	in, _, err := open(d.ctx, d.path, C.CUT_PREVIEW, d.token, d.audio)
	if err != nil {
		return errors.Join(cause, err)
	}
	if err := d.identity.verify(d.path); err != nil {
		C.cut_close(in)
		return err
	}
	if code := C.cut_seek_video(in, C.int64_t(max(0, position))); code < 0 {
		C.cut_close(in)
		return errors.Join(cause, avError("软件预览定位失败", code))
	}
	fmt.Fprintf(os.Stderr, "SilenceCut preview hardware fallback: %v\n", cause)
	C.cut_close(d.in)
	d.in, d.hardware = in, false
	return nil
}

func (d *VideoPreviewDecoder) Next() (int64, *image.RGBA, error) {
	return d.NextAt(-1 << 63)
}

// NextAt discards frames before position without converting their pixels.
func (d *VideoPreviewDecoder) NextAt(position int64) (int64, *image.RGBA, error) {
	var last int64
	hasLast := false
	for {
		if err := d.ctx.Err(); err != nil {
			return 0, nil, err
		}
		var frame C.CutFrame
		kind := C.cut_next(d.in, &frame)
		if kind < 0 {
			if err := d.fallback(max(position, d.position+1), avError("视频预览解码失败", kind)); err != nil {
				return 0, nil, err
			}
			continue
		}
		if kind == 0 {
			if hasLast {
				img, err := d.image(true)
				if err != nil {
					if err = d.fallback(last, err); err != nil {
						return 0, nil, err
					}
					continue
				}
				d.position = last
				return last, img, err
			}
			return 0, nil, io.EOF
		}
		if kind != 2 {
			continue
		}
		if int64(frame.pts) < position {
			if code := C.cut_hold_video(d.in); code < 0 {
				return 0, nil, avError("视频预览缓存失败", code)
			}
			last, hasLast = int64(frame.pts), true
			continue
		}
		img, err := d.image(false)
		if err != nil {
			if err = d.fallback(max(position, d.position+1), err); err != nil {
				return 0, nil, err
			}
			continue
		}
		d.position = int64(frame.pts)
		return int64(frame.pts), img, err
	}
}

func (d *VideoPreviewDecoder) image(previous bool) (*image.RGBA, error) {
	img := image.NewRGBA(image.Rect(0, 0, d.width, d.height))
	if code := C.cut_preview_image(d.in, (*C.uint8_t)(unsafe.Pointer(&img.Pix[0])), C.int(d.width), C.int(d.height), C.int(img.Stride), boolInt(previous)); code < 0 {
		return nil, avError("视频预览画面转换失败", code)
	}
	return rotatePreview(img, d.rotation), nil
}

func rotatePreview(src *image.RGBA, rotation int) *image.RGBA {
	if rotation == 0 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if rotation == 90 || rotation == 270 {
		w, h = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < src.Bounds().Dy(); y++ {
		for x := 0; x < src.Bounds().Dx(); x++ {
			dx, dy := x, y
			switch rotation {
			case 90:
				dx, dy = w-1-y, x
			case 180:
				dx, dy = w-1-x, h-1-y
			case 270:
				dx, dy = y, h-1-x
			}
			copy(dst.Pix[dy*dst.Stride+dx*4:], src.Pix[y*src.Stride+x*4:y*src.Stride+x*4+4])
		}
	}
	return dst
}

func (d *VideoPreviewDecoder) Close() {
	C.cut_close(d.in)
	d.release()
}
