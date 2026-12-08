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

type filteredVideo struct {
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
	v := &filteredVideo{cancel: cancel, done: make(chan struct{}), frames: make(chan filteredVideoFrame, 24), seeks: make(chan filteredVideoSeek, 1), errors: make(chan error, 1)}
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
			pts, img, err := decoder.NextAt(request.position)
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
			i := clipAt(clips, pts)
			if !first && i < len(clips) && !clips[i].Keep {
				if clips[i].End-pts > 5*timeline.Second {
					request.position = clips[i].End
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
				first = false
			case request = <-v.seeks:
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

func (v *filteredVideo) seek(position int64) {
	v.sequence++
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
	first := !v.ready
	v.ready = true
	v.displayed = latest.position
	return first
}

func (v *filteredVideo) close() { v.cancel() }
