package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"silencecut/internal/media"
	"silencecut/internal/timeline"
)

const (
	analysisCacheVersion = 1
	analysisCacheMagic   = "SCWAVE1\n"
	// Keep corrupt cache files from triggering unbounded allocation.
	maxAnalysisCachePeaks = 16 * 1024 * 1024
	maxAnalysisCacheFile  = int64(maxAnalysisCachePeaks*4 + 1<<20 + sha256.Size)
	analysisCacheLimit    = int64(512 << 20)
	analysisCacheTempAge  = 24 * time.Hour
)

type analysisCache struct {
	dir   string
	limit int64
	mu    sync.Mutex
}

type analysisCacheHeader struct {
	Version int                `json:"version"`
	Source  sourceStamp        `json:"source"`
	Audio   analysisCacheAudio `json:"audio"`
	Info    media.Info         `json:"media"`
	Peaks   int                `json:"peaks"`
}

type analysisCacheAudio struct {
	Track int   `json:"track"`
	ID    int64 `json:"id"`
	First bool  `json:"first"`
}

func newAnalysisCache(dir string) *analysisCache {
	if dir == "" {
		return nil
	}
	return &analysisCache{dir: dir, limit: analysisCacheLimit}
}

func (c *analysisCache) waveform(ctx context.Context, path string, file os.FileInfo, progress media.Progress, audio media.AudioChoice) (media.Info, []timeline.Peak, error) {
	if err := ctx.Err(); err != nil {
		return media.Info{}, nil, err
	}
	if info, peaks, ok := c.load(path, stampOf(file), audio); ok {
		progress(1)
		return info, peaks, nil
	}
	info, peaks, err := media.WaveformChoice(ctx, path, progress, audio)
	if err == nil {
		if cacheErr := c.store(path, stampOf(file), audio, info, peaks); cacheErr != nil {
			log.Printf("无法写入波形缓存: %v", cacheErr)
		}
	}
	return info, peaks, err
}

func (c *analysisCache) load(path string, source sourceStamp, audio media.AudioChoice) (media.Info, []timeline.Peak, bool) {
	if c == nil {
		return media.Info{}, nil, false
	}
	f, err := os.Open(c.file(path))
	if err != nil {
		return media.Info{}, nil, false
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.Size() <= int64(len(analysisCacheMagic)+4+sha256.Size) || stat.Size() > maxAnalysisCacheFile {
		return media.Info{}, nil, false
	}
	digest := sha256.New()
	magic := make([]byte, len(analysisCacheMagic))
	if _, err := io.ReadFull(f, magic); err != nil || string(magic) != analysisCacheMagic {
		return media.Info{}, nil, false
	}
	digest.Write(magic)
	var headerSize uint32
	if err := binary.Read(f, binary.LittleEndian, &headerSize); err != nil || headerSize == 0 || headerSize > 1<<20 {
		return media.Info{}, nil, false
	}
	if err := binary.Write(digest, binary.LittleEndian, headerSize); err != nil {
		return media.Info{}, nil, false
	}
	headerBytes := make([]byte, headerSize)
	if _, err := io.ReadFull(f, headerBytes); err != nil {
		return media.Info{}, nil, false
	}
	digest.Write(headerBytes)
	var header analysisCacheHeader
	if err := json.Unmarshal(headerBytes, &header); err != nil || header.Version != analysisCacheVersion ||
		header.Source != source || header.Audio != cacheAudio(audio) || !validCachedInfo(header.Info) ||
		header.Peaks <= 0 || header.Peaks > maxAnalysisCachePeaks {
		return media.Info{}, nil, false
	}
	peakBytes := int64(header.Peaks) * 4
	consumed := int64(len(analysisCacheMagic)) + 4 + int64(headerSize)
	if stat.Size() != consumed+peakBytes+sha256.Size {
		return media.Info{}, nil, false
	}
	raw := make([]byte, peakBytes)
	if _, err := io.ReadFull(f, raw); err != nil {
		return media.Info{}, nil, false
	}
	digest.Write(raw)
	checksum := make([]byte, sha256.Size)
	if _, err := io.ReadFull(f, checksum); err != nil || !bytes.Equal(checksum, digest.Sum(nil)) {
		return media.Info{}, nil, false
	}
	peaks := make([]timeline.Peak, header.Peaks)
	for i := range peaks {
		peaks[i].Min = int16(binary.LittleEndian.Uint16(raw[i*4:]))
		peaks[i].Max = int16(binary.LittleEndian.Uint16(raw[i*4+2:]))
	}
	return header.Info, peaks, true
}

func (c *analysisCache) store(path string, source sourceStamp, audio media.AudioChoice, info media.Info, peaks []timeline.Peak) error {
	if c == nil {
		return nil
	}
	if !validCachedInfo(info) || len(peaks) == 0 || len(peaks) > maxAnalysisCachePeaks {
		return errors.New("波形缓存内容无效")
	}
	header, err := json.Marshal(analysisCacheHeader{
		Version: analysisCacheVersion, Source: source, Audio: cacheAudio(audio), Info: info, Peaks: len(peaks),
	})
	if err != nil {
		return err
	}
	if len(header) > 1<<20 {
		return errors.New("波形缓存头过大")
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(c.dir, ".waveform-*")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	digest := sha256.New()
	w := bufio.NewWriterSize(io.MultiWriter(f, digest), 64<<10)
	if _, err = io.WriteString(w, analysisCacheMagic); err == nil {
		err = binary.Write(w, binary.LittleEndian, uint32(len(header)))
	}
	if err == nil {
		_, err = w.Write(header)
	}
	var raw [64 << 10]byte
	for at := 0; err == nil && at < len(peaks); {
		count := min(len(peaks)-at, len(raw)/4)
		for i := range count {
			peak := peaks[at+i]
			binary.LittleEndian.PutUint16(raw[i*4:], uint16(peak.Min))
			binary.LittleEndian.PutUint16(raw[i*4+2:], uint16(peak.Max))
		}
		_, err = w.Write(raw[:count*4])
		at += count
	}
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		_, err = f.Write(digest.Sum(nil))
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(temp, c.file(path)); err != nil {
		return fmt.Errorf("发布波形缓存: %w", err)
	}
	if err := c.prune(); err != nil {
		log.Printf("无法清理波形缓存: %v", err)
	}
	return nil
}

func (c *analysisCache) prune() error {
	if c == nil {
		return nil
	}
	return c.trim(c.limit, analysisCacheTempAge)
}

func (c *analysisCache) trim(limit int64, tempAge time.Duration) error {
	if c == nil {
		return nil
	}
	if limit <= 0 {
		return errors.New("波形缓存上限无效")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := os.ReadDir(c.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	type cacheFile struct {
		path     string
		size     int64
		modified time.Time
	}
	var files []cacheFile
	var total int64
	var errs []error
	now := time.Now()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		path := filepath.Join(c.dir, entry.Name())
		if strings.HasPrefix(entry.Name(), ".waveform-") {
			if now.Sub(info.ModTime()) > tempAge {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
				}
			}
			continue
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".scw") {
			continue
		}
		files = append(files, cacheFile{path: path, size: info.Size(), modified: info.ModTime()})
		total += info.Size()
	}
	if total > limit {
		slices.SortFunc(files, func(a, b cacheFile) int {
			return a.modified.Compare(b.modified)
		})
		for _, file := range files {
			if total <= limit {
				break
			}
			if err := os.Remove(file.path); err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
				}
				continue
			}
			total -= file.size
		}
	}
	return errors.Join(errs...)
}

func (c *analysisCache) file(path string) string {
	normalized := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		normalized = strings.ToLower(normalized)
	}
	digest := sha256.Sum256([]byte(normalized))
	return filepath.Join(c.dir, fmt.Sprintf("%x.scw", digest))
}

func cacheAudio(audio media.AudioChoice) analysisCacheAudio {
	return analysisCacheAudio{Track: audio.Track, ID: audio.ID, First: audio.First}
}

func validCachedInfo(info media.Info) bool {
	return info.Duration > 0 && info.Duration <= int64((1<<63-1)/time.Microsecond) && info.Rate > 0 && info.Channels > 0
}
