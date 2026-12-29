package main

import (
	"context"
	"errors"
	"image"
	"io"
	"os"
	"slices"

	"github.com/egoist/mygo/ui"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

type filteredVideoFrame struct {
	position int64
	image    *image.RGBA
	sequence uint64
}

type filteredVideoSeek struct {
	position int64
	sequence uint64
}

func (request filteredVideoSeek) shouldSkip(pts, end int64) bool {
	// Seeking past the last video frame can return that frame again.
	return end > request.position && end-pts > 5*timeline.Second
}

const previewQueueSize = 8

type filteredVideo struct {
	recycled  chan *image.RGBA
	current   *image.RGBA
	cancel    context.CancelFunc
	done      chan struct{}
	frames    chan filteredVideoFrame
	seeks     chan filteredVideoSeek
	errors    chan error
	sequence  uint64
	bitmap    *ui.Bitmap
	next      *filteredVideoFrame
	ready     bool
	displayed int64
}

func startFilteredVideo(ctx context.Context, path string, file os.FileInfo, choice media.AudioChoice, position int64, clips []timeline.Clip) *filteredVideo {
	ctx, cancel := context.WithCancel(ctx)
	clips = slices.Clone(clips)
	v := &filteredVideo{cancel: cancel, done: make(chan struct{}), frames: make(chan filteredVideoFrame, previewQueueSize), recycled: make(chan *image.RGBA, previewQueueSize+2), seeks: make(chan filteredVideoSeek, 1), errors: make(chan error, 1)}
	v.sequence++
	go func() {
		defer close(v.done)
		if err := checkPreviewSource(path, file); err != nil {
			v.report(ctx, err)
			return
		}
		decoder, err := media.OpenVideoPreview(ctx, path, choice)
		if err != nil {
			v.report(ctx, err)
			return
		}
		defer decoder.Close()
		if err := checkPreviewSource(path, file); err != nil {
			v.report(ctx, err)
			return
		}
		request := filteredVideoSeek{position: position, sequence: 1}
		first := true
		var dst *image.RGBA
		var skipTo int64
		accept := func(pts int64) bool {
			if first {
				return true
			}
			i := clipAt(clips, pts)
			if i >= len(clips) || clips[i].Keep {
				return true
			}
			skipTo = clips[i].End
			return false
		}
		if err := decoder.SeekTime(request.position); err != nil {
			v.report(ctx, err)
			return
		}
		for {
			select {
			case request = <-v.seeks:
				first = true
				if err := decoder.SeekTime(request.position); err != nil {
					v.report(ctx, err)
					return
				}
			default:
			}
			if dst == nil {
				select {
				case dst = <-v.recycled:
				default:
				}
			}
			pts, img, err := decoder.NextPreview(request.position, dst, accept)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					v.report(ctx, err)
					return
				}
				select {
				case request = <-v.seeks:
					first = true
					if err := decoder.SeekTime(request.position); err != nil {
						v.report(ctx, err)
						return
					}
					continue
				case <-ctx.Done():
					return
				}
			}
			if img == nil {
				if request.shouldSkip(pts, skipTo) {
					request.position = skipTo
					if err := decoder.SeekTime(request.position); err != nil {
						v.report(ctx, err)
						return
					}
				}
				continue
			}
			frame := filteredVideoFrame{position: pts, image: img, sequence: request.sequence}
			select {
			case v.frames <- frame:
				dst = nil
				first = false
			case request = <-v.seeks:
				dst = img
				first = true
				if err := decoder.SeekTime(request.position); err != nil {
					v.report(ctx, err)
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return v
}

func (v *filteredVideo) report(ctx context.Context, err error) {
	if ctx.Err() == nil {
		v.errors <- err
	}
}

func (v *filteredVideo) recycle(img *image.RGBA) {
	if img != nil {
		select {
		case v.recycled <- img:
		default:
		}
	}
}

func (v *filteredVideo) seek(position int64) {
	v.sequence++
	if v.next != nil {
		v.recycle(v.next.image)
	}
	v.ready, v.next = false, nil
	request := filteredVideoSeek{position: position, sequence: v.sequence}
	select {
	case <-v.seeks:
	default:
	}
	v.seeks <- request
}

func (v *filteredVideo) update(position int64) bool {
	var latest *filteredVideoFrame
	for {
		if v.next != nil {
			if v.next.sequence == v.sequence && v.next.position > position {
				break
			}
			if v.next.sequence == v.sequence {
				latest = v.next
			}
			v.next = nil
		}
		select {
		case frame := <-v.frames:
			if frame.sequence != v.sequence {
				v.recycle(frame.image)
				continue
			}
			if frame.position > position && latest != nil {
				v.next = &frame
				break
			}
			if frame.position > position && v.ready {
				v.next = &frame
				break
			}
			if latest != nil {
				v.recycle(latest.image)
			}
			latest = &frame
		default:
		}
		if v.next != nil || latest == nil {
			break
		}
		if len(v.frames) == 0 {
			break
		}
	}
	if latest == nil {
		return false
	}
	if v.bitmap == nil {
		v.bitmap = ui.NewBitmap(latest.image)
	} else {
		v.bitmap.Update(latest.image)
	}
	// Bitmap.Update borrows the pixels until the following update.
	v.recycle(v.current)
	v.current = latest.image
	first := !v.ready
	v.ready = true
	v.displayed = latest.position
	return first
}

func (v *filteredVideo) close() { v.cancel() }
