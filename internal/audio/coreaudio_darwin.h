// Native CoreAudio for macOS. See coreaudio_darwin.c for why this exists.

#ifndef STERNA_COREAUDIO_H
#define STERNA_COREAUDIO_H

#include <stdint.h>

// Enumeration. Names are not unique — the AIOC registers two devices both
// called "AIOC Audio" — so the UID is the only safe handle, and the channel
// counts are what tell the two apart.
int ca_device_count(void);
float ca_output_volume(const char *uid);
float ca_input_volume(const char *uid);
int ca_set_output_volume(const char *uid, float vol);
int ca_device_info(int idx, char *name, int name_len, char *uid, int uid_len,
                   int *in_ch, int *out_ch, double *rate);
int ca_default_uid(int want_input, char *uid, int uid_len);

// Capture. Runs until closed, filling a ring the reader drains.
typedef struct ca_capture ca_capture;
ca_capture *ca_capture_open(const char *uid, int chunk_samples, int *err);
int ca_capture_read(ca_capture *c, int16_t *out, int n);
unsigned long long ca_capture_overruns(ca_capture *c);
void ca_capture_close(ca_capture *c);
// How many chunks the capture path can hold on this side of the boundary: the
// ring and the queue's own buffers.
int ca_capture_depth_chunks(void);

// Playback. ca_player_play returns only once the samples have left the card.
typedef struct ca_player ca_player;
ca_player *ca_player_open(const char *uid, int *err);
int ca_player_play(ca_player *p, const int16_t *samples, int n);
// What ca_player_play returns when the output unit did not take the audio
// within the audio's own length and a grace period. Not an OSStatus: CoreAudio
// has none for a unit that has simply gone quiet.
#define CA_PLAY_STALLED (-2000000001)
// The wait ca_player_play makes, on a player nothing renders: nonzero when it
// ran out of time, which is the only way it can end. For the deadline's test.
int ca_player_wait_unrendered(double limit);
void ca_player_close(ca_player *p);

#endif
