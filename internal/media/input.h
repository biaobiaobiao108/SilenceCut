#ifndef SILENCECUT_INPUT_H
#define SILENCECUT_INPUT_H

#include <libavcodec/avcodec.h>
#include <libavformat/avformat.h>
#include <libswresample/swresample.h>
#include <libswscale/swscale.h>

struct CutInput {
    AVFormatContext *format;
    AVCodecContext *decoder[2];
    AVPacket *packet;
    AVFrame *decoded, *audio, *last_video, *pending, *preview_download;
    AVChannelLayout layout, source_layout;
    SwrContext *convert;
    struct SwsContext *preview_scale;
    struct SwsContext *preview_tone_map;
    int audio_index, video_index, active, eof, drain, rate, source_format, source_rate;
    int convert_flush, resampled_eof, pending_audio;
    int mode;
    enum AVPixelFormat hardware_format;
    int64_t origin, next_pts[2];
};

#endif
