#ifndef SILENCECUT_FFMPEG_H
#define SILENCECUT_FFMPEG_H

#include <stdint.h>

typedef struct CutInput CutInput;
typedef struct CutOutput CutOutput;
typedef struct CutCancel CutCancel;

enum { CUT_AUDIO_ONLY, CUT_SOFTWARE, CUT_HARDWARE_ENCODER, CUT_HARDWARE, CUT_DIRECT, CUT_PREVIEW, CUT_PREVIEW_HARDWARE };
enum { CUT_VIDEO_ENCODE_ERROR = 1, CUT_VIDEO_DECODE_ERROR };
enum { CUT_AUDIO_TRACK_NOT_FOUND = -0x60000001 };

typedef struct {
    int64_t duration;
    int rate, channels, video, width, height, hardware_decoder;
    int audio_track, audio_default;
    int64_t audio_track_id;
} CutInfo;

typedef struct {
    int64_t pts;
    int samples, video_error, seek_error;
    const float *audio;
} CutFrame;

CutCancel *cut_cancel_new(void);
void cut_cancel_set(CutCancel *cancel);
void cut_cancel_free(CutCancel *cancel);
CutInput *cut_open(const char *path, int mode, CutCancel *cancel, CutInfo *info,
                   int audio_track, int64_t audio_track_id, int first_decodable, int *err);
void cut_close(CutInput *in);
int cut_skip_gap(CutInput *in, int64_t after, int64_t before, int initial);
int cut_seek_audio(CutInput *in, int64_t position);
int cut_seek_video(CutInput *in, int64_t position);
int cut_preview_image(CutInput *in, uint8_t *pixels, int width, int height, int stride, int previous);
int cut_preview_rotation(CutInput *in);
void cut_preview_aspect(CutInput *in, int *num, int *den);
void cut_audio_stereo(CutInput *in);
int cut_next(CutInput *in, CutFrame *frame);
int cut_hold_video(CutInput *in);
void cut_error(int code, char *buf, int size);

CutOutput *cut_create(CutInput *in, const char *path, int64_t duration, int *err, int *video_error);
int cut_audio(CutOutput *out, const float *data, int samples);
int cut_video(CutOutput *out, CutInput *in, int64_t pts, int64_t duration, int *video_error);
int cut_finish(CutOutput *out, int *video_error);
void cut_discard(CutOutput *out);

#endif
