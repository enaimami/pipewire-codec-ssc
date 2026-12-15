/* Spa A2DP Samsung Scalable / Seamless Codec (SSC) — source (encoder) side */
/* SPDX-License-Identifier: MIT */
/*
 * Vendor codec 0x00000075 / 0x0103. Capability: one flags byte after the vendor header.
 *   0x80 legacy UHQ 96 kHz, 0x40 32 kHz (unused), 0x20 44.1 kHz, 0x10 48 kHz,
 *   0x08 unlimited bitrate (192k instead of 128k), 0x04 HiFi 48 kHz/24-bit,
 *   0x02 UHQ v2 96 kHz/24-bit, 0x01 "do not pick UHQ v2".
 * Media packet: RTP header (12 bytes) + 1..2 SSC frames, no payload header.
 * RTP timestamp is a packet counter (as Samsung's stack does).
 *
 * Settings (bluez5 monitor properties):
 *   bluez5.a2dp.ssc.mode = auto | hifi | 44100 | 48000 | uhq   (default auto: HiFi > 44.1 > 48)
 *
 * Builds against PipeWire 1.0 – 1.6. Older private interfaces are selected with
 * SSC_NO_* defines, which the rebuild script derives from the downloaded media-codecs.h:
 *   SSC_NO_KIND               no media_codec.kind (uses .bap = false), PipeWire < 1.6
 *   SSC_NO_CONFIG_DATA        select_config() without config_data,     PipeWire < 1.6
 *   SSC_NO_FILL_CAPS_SETTINGS fill_caps() without settings,             PipeWire < 1.4
 *   SSC_NO_LOG_TOPIC          no per-plugin log topic,                  PipeWire < 1.2
 *   SSC_NO_GET_DELAY          no get_delay(),                           PipeWire < 1.4
 */

#include <unistd.h>
#include <string.h>
#include <stddef.h>
#include <errno.h>
#include <stdlib.h>
#include <arpa/inet.h>

#include <spa/param/audio/raw.h>
#include <spa/param/audio/format.h>
#include <spa/param/audio/format-utils.h>
#include <spa/utils/string.h>
#include <spa/utils/dict.h>

#include "rtp.h"
#include "media-codecs.h"

#include "ssc_encoder.h"

#ifndef SSC_CODEC_ENUM_ID
/* No SSC entry in this PipeWire's enum: borrow the (unbuilt) LC3plus HR slot. */
#define SSC_CODEC_ENUM_ID SPA_BLUETOOTH_AUDIO_CODEC_LC3PLUS_HR
#endif
#ifndef SSC_FACTORY_BASENAME
#define SSC_FACTORY_BASENAME "lc3plus"
#endif

/* Compatibility with older private codec interfaces (see top of file) */
#ifdef SSC_NO_FILL_CAPS_SETTINGS
#define SSC_FILL_CAPS_SETTINGS
#else
#define SSC_FILL_CAPS_SETTINGS const struct spa_dict *settings,
#endif
#ifdef SSC_NO_CONFIG_DATA
#define SSC_CONFIG_DATA_PARAM
#define SSC_CONFIG_DATA_ARG
#else
#define SSC_CONFIG_DATA_PARAM , void **config_data
#define SSC_CONFIG_DATA_ARG , NULL
#endif

#define SSC_VENDOR_ID	0x00000075
#define SSC_CODEC_ID	0x0103

#define SSC_F_UHQ_LEGACY	0x80
#define SSC_F_32000		0x40
#define SSC_F_44100		0x20
#define SSC_F_48000		0x10
#define SSC_F_UNLIMITED		0x08
#define SSC_F_HIFI		0x04
#define SSC_F_UHQ2		0x02
#define SSC_F_NO_UHQ2		0x01
#define SSC_F_MODE_MASK		(SSC_F_UHQ_LEGACY | SSC_F_32000 | SSC_F_44100 | SSC_F_48000 | SSC_F_HIFI | SSC_F_UHQ2)

typedef struct {
	a2dp_vendor_codec_t info;
	uint8_t flags;
} __attribute__ ((packed)) a2dp_ssc_t;

static struct spa_log *log;

/* Bitrate per busy level 0..3, taken from Samsung's stack */
static const int rates_unlimited[4] = { 192000, 192000, 128000, 88000 };
static const int rates_limited[4]   = { 128000, 128000, 128000, 88000 };
static const int rates_uhq_legacy[4] = { 328000, 328000, 328000, 328000 };
static const int rates_uhq2[4]      = { 584000, 584000, 291000, 152000 };

struct impl {
	ssc_encoder *enc;

	size_t mtu;
	int rate;		/* PCM rate */
	int mode_rate;		/* 44100/48000 share a mode; 96000 its own */
	bool wide;		/* S32 input (HiFi/UHQ) */
	const int *rates;
	int level;		/* current busy level 0..3 */
	int min_level;		/* user cap */

	int codesize;		/* PCM bytes per frame */

	struct rtp_header *header;
	int packet_size;
	int frames;		/* frames in current packet */
	int frames_per_packet;
	int bitrate;		/* bitrate for current packet */
	uint32_t pkt_counter;
};

static int config_mode(uint8_t flags)
{
	switch (flags & SSC_F_MODE_MASK) {
	case SSC_F_44100:
	case SSC_F_48000:
	case SSC_F_HIFI:
	case SSC_F_UHQ2:
	case SSC_F_UHQ_LEGACY:
		return flags & SSC_F_MODE_MASK;
	default:
		return -EINVAL;
	}
}

static int mode_rate(int mode)
{
	switch (mode) {
	case SSC_F_44100: return 44100;
	case SSC_F_48000:
	case SSC_F_HIFI: return 48000;
	case SSC_F_UHQ2:
	case SSC_F_UHQ_LEGACY: return 96000;
	}
	return -EINVAL;
}

static bool mode_wide(int mode)
{
	return mode == SSC_F_HIFI || mode == SSC_F_UHQ2 || mode == SSC_F_UHQ_LEGACY;
}

static int codec_fill_caps(const struct media_codec *codec, uint32_t flags,
		SSC_FILL_CAPS_SETTINGS uint8_t caps[A2DP_MAX_CAPS_SIZE])
{
	a2dp_ssc_t conf = {
		.info = codec->vendor,
		.flags = SSC_F_44100 | SSC_F_48000 | SSC_F_UNLIMITED | SSC_F_HIFI | SSC_F_UHQ2,
	};
	memcpy(caps, &conf, sizeof(conf));
	return sizeof(conf);
}

static int codec_select_config(const struct media_codec *codec, uint32_t flags,
		const void *caps, size_t caps_size,
		const struct media_codec_audio_info *info,
		const struct spa_dict *settings, uint8_t config[A2DP_MAX_CAPS_SIZE]
		SSC_CONFIG_DATA_PARAM)
{
	a2dp_ssc_t conf;
	const char *str = settings ? spa_dict_lookup(settings, "bluez5.a2dp.ssc.mode") : NULL;
	uint8_t cap, mode = 0;

	if (caps_size < sizeof(conf))
		return -EINVAL;
	memcpy(&conf, caps, sizeof(conf));

	if (codec->vendor.vendor_id != conf.info.vendor_id ||
	    codec->vendor.codec_id != conf.info.codec_id)
		return -ENOTSUP;

	cap = conf.flags;

	if (spa_streq(str, "uhq") && (cap & SSC_F_UHQ2) && !(cap & SSC_F_NO_UHQ2))
		mode = SSC_F_UHQ2;
	else if (spa_streq(str, "44100") && (cap & SSC_F_44100))
		mode = SSC_F_44100;
	else if (spa_streq(str, "48000") && (cap & SSC_F_48000))
		mode = SSC_F_48000;
	else if ((str == NULL || spa_streq(str, "auto") || spa_streq(str, "hifi") || spa_streq(str, "uhq"))
			&& (cap & SSC_F_HIFI))
		mode = SSC_F_HIFI;
	else if (cap & SSC_F_44100)
		mode = SSC_F_44100;
	else if (cap & SSC_F_48000)
		mode = SSC_F_48000;
	else
		return -ENOTSUP;

	conf.flags = mode | (cap & SSC_F_UNLIMITED);
	memcpy(config, &conf, sizeof(conf));
	return sizeof(conf);
}

static int codec_caps_preference_cmp(const struct media_codec *codec, uint32_t flags,
		const void *caps1, size_t caps1_size, const void *caps2, size_t caps2_size,
		const struct media_codec_audio_info *info, const struct spa_dict *global_settings)
{
	a2dp_ssc_t c1, c2;
	int r1, r2;

	r1 = codec->select_config(codec, flags, caps1, caps1_size, info, global_settings, (uint8_t *)&c1 SSC_CONFIG_DATA_ARG);
	r2 = codec->select_config(codec, flags, caps2, caps2_size, info, global_settings, (uint8_t *)&c2 SSC_CONFIG_DATA_ARG);
	r1 = r1 == (int)sizeof(a2dp_ssc_t);
	r2 = r2 == (int)sizeof(a2dp_ssc_t);
	if (r1 != r2 || !r1)
		return r2 - r1;
	/* prefer unlimited bitrate */
	return (int)!!(c2.flags & SSC_F_UNLIMITED) - (int)!!(c1.flags & SSC_F_UNLIMITED);
}

static int codec_validate_config(const struct media_codec *codec, uint32_t flags,
			const void *caps, size_t caps_size,
			struct spa_audio_info *info)
{
	a2dp_ssc_t conf;
	int mode;

	if (caps == NULL || caps_size < sizeof(conf))
		return -EINVAL;
	memcpy(&conf, caps, sizeof(conf));

	if ((mode = config_mode(conf.flags)) < 0)
		return -EINVAL;

	spa_zero(*info);
	info->media_type = SPA_MEDIA_TYPE_audio;
	info->media_subtype = SPA_MEDIA_SUBTYPE_raw;
	info->info.raw.format = mode_wide(mode) ? SPA_AUDIO_FORMAT_S32 : SPA_AUDIO_FORMAT_S16;
	info->info.raw.rate = mode_rate(mode);
	info->info.raw.channels = 2;
	info->info.raw.position[0] = SPA_AUDIO_CHANNEL_FL;
	info->info.raw.position[1] = SPA_AUDIO_CHANNEL_FR;
	return 0;
}

static int codec_enum_config(const struct media_codec *codec, uint32_t flags,
		const void *caps, size_t caps_size, uint32_t id, uint32_t idx,
		struct spa_pod_builder *b, struct spa_pod **param)
{
	struct spa_audio_info info;
	struct spa_pod_frame f[1];
	uint32_t position[2] = { SPA_AUDIO_CHANNEL_FL, SPA_AUDIO_CHANNEL_FR };
	int res;

	if (idx > 0)
		return 0;
	if ((res = codec_validate_config(codec, flags, caps, caps_size, &info)) < 0)
		return res;

	spa_pod_builder_push_object(b, &f[0], SPA_TYPE_OBJECT_Format, id);
	spa_pod_builder_add(b,
			SPA_FORMAT_mediaType,      SPA_POD_Id(SPA_MEDIA_TYPE_audio),
			SPA_FORMAT_mediaSubtype,   SPA_POD_Id(SPA_MEDIA_SUBTYPE_raw),
			SPA_FORMAT_AUDIO_format,   SPA_POD_Id(info.info.raw.format),
			SPA_FORMAT_AUDIO_rate,     SPA_POD_Int(info.info.raw.rate),
			SPA_FORMAT_AUDIO_channels, SPA_POD_Int(2),
			SPA_FORMAT_AUDIO_position, SPA_POD_Array(sizeof(uint32_t), SPA_TYPE_Id, 2, position),
			0);
	*param = spa_pod_builder_pop(b, &f[0]);
	return *param == NULL ? -EIO : 1;
}

/* Frames per packet for a bitrate, as Samsung does; then clamp to MTU */
static int frames_for(struct impl *this, int bitrate)
{
	int fb = ssc_encoder_frame_bytes(this->mode_rate, bitrate);
	int n = 1;

	if (this->mode_rate == 96000 && bitrate != 584000)
		n = 2;
	while (n > 1 && (size_t)(sizeof(struct rtp_header) + n * fb) > this->mtu)
		n--;
	return n;
}

static int pick_level(struct impl *this, int level)
{
	/* lowest level >= requested whose single frame fits in the MTU */
	for (; level < 4; level++) {
		int fb = ssc_encoder_frame_bytes(this->mode_rate, this->rates[level]);
		if (fb > 0 && sizeof(struct rtp_header) + (size_t)fb <= this->mtu)
			return level;
	}
	return -1;
}

static void *codec_init(const struct media_codec *codec, uint32_t flags,
		void *config, size_t config_len, const struct spa_audio_info *info,
		void *props, size_t mtu)
{
	struct impl *this = NULL;
	struct spa_audio_info ci;
	a2dp_ssc_t conf;
	int res, mode;

	if (config_len < sizeof(conf)) {
		res = -EINVAL;
		goto error;
	}
	memcpy(&conf, config, sizeof(conf));

	if ((res = codec_validate_config(codec, flags, config, config_len, &ci)) < 0)
		goto error;
	if (info->media_type != SPA_MEDIA_TYPE_audio ||
	    info->media_subtype != SPA_MEDIA_SUBTYPE_raw ||
	    info->info.raw.format != ci.info.raw.format ||
	    info->info.raw.channels != 2) {
		res = -EINVAL;
		goto error;
	}

	if ((this = calloc(1, sizeof(*this))) == NULL) {
		res = -errno;
		goto error;
	}

	mode = config_mode(conf.flags);
	this->mtu = mtu;
	this->rate = ci.info.raw.rate;
	this->mode_rate = this->rate == 96000 ? 96000 : 44100;
	this->wide = mode_wide(mode);

	if (mode == SSC_F_UHQ2)
		this->rates = rates_uhq2;
	else if (mode == SSC_F_UHQ_LEGACY)
		this->rates = rates_uhq_legacy;
	else if (conf.flags & SSC_F_UNLIMITED)
		this->rates = rates_unlimited;
	else
		this->rates = rates_limited;

	this->min_level = pick_level(this, 0);
	if (this->min_level < 0) {
		spa_log_error(log, "SSC: MTU %zu too small", mtu);
		res = -EINVAL;
		goto error;
	}
	this->level = this->min_level;

	this->enc = ssc_encoder_create(this->rate);
	if (this->enc == NULL) {
		res = -ENOMEM;
		goto error;
	}

	this->codesize = SSC_ENC_FRAME_SAMPLES * 2 * (this->wide ? 4 : 2);

	spa_log_info(log, "SSC: rate:%d mode:0x%02x %s mtu:%zu bitrate:%d",
			this->rate, conf.flags, this->wide ? "S32" : "S16", mtu,
			this->rates[this->level]);
	return this;

error:
	if (this && this->enc)
		ssc_encoder_destroy(this->enc);
	free(this);
	errno = -res;
	return NULL;
}

static void codec_deinit(void *data)
{
	struct impl *this = data;
	ssc_encoder_destroy(this->enc);
	free(this);
}

static int codec_get_block_size(void *data)
{
	struct impl *this = data;
	return this->codesize;
}

static int codec_start_encode(void *data,
		void *dst, size_t dst_size, uint16_t seqnum, uint32_t timestamp)
{
	struct impl *this = data;
	size_t hs = sizeof(struct rtp_header);

	if (dst_size <= hs)
		return -EINVAL;

	this->header = (struct rtp_header *)dst;
	memset(dst, 0, hs);
	this->header->v = 2;
	this->header->pt = 96;
	this->header->sequence_number = htons(seqnum);
	this->header->timestamp = htonl(++this->pkt_counter);
	this->header->ssrc = htonl(1);

	this->bitrate = this->rates[this->level];
	this->frames_per_packet = frames_for(this, this->bitrate);
	this->frames = 0;
	this->packet_size = hs;
	return hs;
}

static int codec_encode(void *data,
		const void *src, size_t src_size,
		void *dst, size_t dst_size,
		size_t *dst_out, int *need_flush)
{
	struct impl *this = data;
	int res;

	if (src_size < (size_t)this->codesize) {
		*dst_out = 0;
		return 0;
	}

	dst_size = SPA_MIN(dst_size, this->mtu - this->packet_size);

	if (this->wide)
		res = ssc_encode_s32(this->enc, src, 32, this->bitrate, 0, dst, dst_size);
	else
		res = ssc_encode(this->enc, src, this->bitrate, 0, dst, dst_size);
	if (res < 0) {
		spa_log_error(log, "SSC: encode failed: %d (dst %zu, bitrate %d)", res, dst_size, this->bitrate);
		return -EINVAL;
	}

	*dst_out = res;
	this->packet_size += res;
	this->frames++;
	*need_flush = this->frames >= this->frames_per_packet ? NEED_FLUSH_ALL : NEED_FLUSH_NO;

	return this->codesize;
}

static int codec_reduce_bitpool(void *data)
{
	struct impl *this = data;
	int l = pick_level(this, SPA_MIN(this->level + 1, 3));
	if (l >= 0)
		this->level = l;
	return this->rates[this->level];
}

static int codec_increase_bitpool(void *data)
{
	struct impl *this = data;
	if (this->level > this->min_level)
		this->level--;
	return this->rates[this->level];
}

/* PipeWire < 1.6 calls abr_process() without a NULL check (media-sink.c send_buffer) */
static int codec_abr_process(void *data, size_t unsent)
{
	return -ENOTSUP;
}

/* MDCT window overlap (SSCE_OVERLAP): the encoder's lookahead */
#define SSC_ENC_DELAY_SAMPLES 108

static SPA_UNUSED void codec_get_delay(void *data, uint32_t *encoder, uint32_t *decoder)
{
	if (encoder)
		*encoder = SSC_ENC_DELAY_SAMPLES;
	if (decoder)
		*decoder = 0;
}

static void codec_set_log(struct spa_log *global_log)
{
	log = global_log;
#ifndef SSC_NO_LOG_TOPIC
	spa_log_topic_init(log, &codec_plugin_log_topic);
#endif
}

const struct media_codec a2dp_codec_ssc = {
	.id = SSC_CODEC_ENUM_ID,
#ifdef SSC_NO_KIND
	.bap = false,
#else
	.kind = MEDIA_CODEC_A2DP,
#endif
	.codec_id = A2DP_CODEC_VENDOR,
	.vendor = { .vendor_id = SSC_VENDOR_ID, .codec_id = SSC_CODEC_ID },
	.name = "ssc",
	.description = "Samsung Seamless Codec (SSC)",
	.fill_caps = codec_fill_caps,
	.select_config = codec_select_config,
	.enum_config = codec_enum_config,
	.validate_config = codec_validate_config,
	.caps_preference_cmp = codec_caps_preference_cmp,
	.init = codec_init,
	.deinit = codec_deinit,
	.get_block_size = codec_get_block_size,
	.start_encode = codec_start_encode,
	.encode = codec_encode,
	.reduce_bitpool = codec_reduce_bitpool,
	.abr_process = codec_abr_process,
	.increase_bitpool = codec_increase_bitpool,
	.set_log = codec_set_log,
#ifndef SSC_NO_GET_DELAY
	.get_delay = codec_get_delay,
#endif
};

MEDIA_CODEC_EXPORT_DEF(
	SSC_FACTORY_BASENAME,
	&a2dp_codec_ssc
);
