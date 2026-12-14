// A stand-in for libntgcalls with the same C ABI (ntgcalls.h, v3), for
// abi_test.go: it records what it is given, struct arguments by value
// included, and fires every callback, from the calling thread or another.
#include <pthread.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct { int32_t state, kind; } ntg_connection_info;
typedef struct { int32_t level, source; const char* file; uint32_t line; const char* message; } ntg_log_message;
typedef struct { int32_t media_source; uint32_t sample_rate; uint8_t channel_count; char* input; bool keep_open; } ntg_audio_description;
typedef struct { int32_t media_source; int16_t width, height; uint8_t fps; char* input; bool keep_open; } ntg_video_description;
typedef struct { ntg_audio_description *microphone, *speaker; ntg_video_description *camera, *screen; } ntg_media_description;
typedef struct { int64_t ts; int32_t rotation; uint16_t width, height; } ntg_frame_data;
typedef struct { int64_t ssrc; uint8_t* data; size_t data_len; ntg_frame_data frame_data; } ntg_frame;
typedef struct { int32_t min_layer, max_layer; bool udp_p2p, udp_reflector; char** library_versions; size_t library_versions_len; } ntg_protocol;
typedef struct { uint64_t id; char *ipv4, *ipv6; uint16_t port; char *username, *password; bool turn, stun, tcp; uint8_t* peer_tag; size_t peer_tag_len; } ntg_rtc_server;
typedef struct { int64_t key; int32_t playback, capture; } ntg_call_info_entry;

typedef void (*log_cb)(ntg_log_message, void*);
typedef void (*frames_cb)(void*, int64_t, int32_t, int32_t, const ntg_frame*, size_t, void*);
typedef void (*signaling_cb)(void*, int64_t, const uint8_t*, size_t, void*);
typedef void (*connection_cb)(void*, int64_t, ntg_connection_info, void*);
typedef void (*stream_end_cb)(void*, int64_t, int32_t, int32_t, void*);

typedef struct {
    frames_cb frames; void* frames_ud;
    signaling_cb signaling; void* signaling_ud;
    connection_cb connection; void* connection_ud;
    stream_end_cb stream_end; void* stream_end_ud;
} instance;

static log_cb g_log; static void* g_log_ud;
static __thread char last_error[128];
static char report[4096];
static int frees;

static void note(const char* fmt, ...) __attribute__((format(printf, 1, 2)));
#include <stdarg.h>
static void note(const char* fmt, ...) {
    size_t n = strlen(report);
    va_list ap; va_start(ap, fmt);
    vsnprintf(report + n, sizeof report - n, fmt, ap);
    va_end(ap);
}

const char* fake_report(void) { return report; }
int fake_frees(void) { return frees; }
void fake_reset(void) { report[0] = 0; frees = 0; }

const char* ntg_get_version(void) { return "fake-3"; }
const char* ntg_last_error(void) { return last_error; }
void ntg_set_log_callback(log_cb cb, void* ud) { g_log = cb; g_log_ud = ud; }

void* ntg_instance_create(void) { return calloc(1, sizeof(instance)); }
void ntg_instance_destroy(void* h) { free(h); note("destroy;"); }

int32_t ntg_get_protocol(ntg_protocol* out) {
    out->min_layer = 65; out->max_layer = 92; out->udp_p2p = true; out->udp_reflector = true;
    out->library_versions_len = 2;
    out->library_versions = malloc(2 * sizeof(char*));
    out->library_versions[0] = strdup("11.0.0");
    out->library_versions[1] = strdup("13.0.0");
    return 0;
}
void ntg_protocol_free(ntg_protocol* p) {
    for (size_t i = 0; i < p->library_versions_len; i++) free(p->library_versions[i]);
    free(p->library_versions); p->library_versions = NULL; frees++;
}
void ntg_call_info_entry_free(ntg_call_info_entry* e, size_t n) { (void)n; free(e); frees++; }
void ntg_string_free(char* s) { free(s); frees++; }

int32_t ntg_create_p2p_call(void* h, int64_t user) {
    (void)h;
    if (user < 0) { snprintf(last_error, sizeof last_error, "bad user %lld", (long long)user); return -206; }
    note("create %lld;", (long long)user);
    return 0;
}
int32_t ntg_skip_exchange(void* h, int64_t user, const uint8_t* key, size_t n, bool outgoing) {
    (void)h; note("skip %lld", (long long)user);
    for (size_t i = 0; i < n; i++) note(" %d", key[i]);
    note(" out=%d;", outgoing);
    return 0;
}
int32_t ntg_connect_p2p(void* h, int64_t user, const ntg_rtc_server* s, size_t n, const char** v, size_t nv, bool p2p, const char* custom) {
    (void)h; note("connect %lld", (long long)user);
    for (size_t i = 0; i < n; i++) {
        note(" [%llu %s %s %u %s %s %d%d%d", (unsigned long long)s[i].id, s[i].ipv4, s[i].ipv6, s[i].port, s[i].username, s[i].password, s[i].turn, s[i].stun, s[i].tcp);
        for (size_t j = 0; j < s[i].peer_tag_len; j++) note(" %d", s[i].peer_tag[j]);
        note("]");
    }
    for (size_t i = 0; i < nv; i++) note(" v=%s", v[i]);
    note(" p2p=%d custom=%s;", p2p, custom ? custom : "NULL");
    return 0;
}
static void audio(const char* name, const ntg_audio_description* a) {
    if (!a) { note(" %s=-", name); return; }
    note(" %s=%d/%u/%u/'%s'/%d", name, a->media_source, a->sample_rate, a->channel_count, a->input, a->keep_open);
}
static void video(const char* name, const ntg_video_description* v) {
    if (!v) { note(" %s=-", name); return; }
    note(" %s=%d/%dx%d/%u/'%s'/%d", name, v->media_source, v->width, v->height, v->fps, v->input, v->keep_open);
}
int32_t ntg_set_stream_sources(void* h, int64_t chat, int32_t mode, ntg_media_description m) {
    (void)h; note("sources %lld mode=%d", (long long)chat, mode);
    audio("mic", m.microphone); audio("speaker", m.speaker); video("camera", m.camera); video("screen", m.screen);
    note(";");
    return 0;
}
int32_t ntg_send_external_frame(void* h, int64_t chat, int32_t device, const uint8_t* d, size_t n, ntg_frame_data fd) {
    (void)h; note("frame %lld dev=%d len=%zu first=%d last=%d ts=%lld rot=%d %ux%u;", (long long)chat, device, n, n ? d[0] : -1, n ? d[n - 1] : -1,
                  (long long)fd.ts, fd.rotation, fd.width, fd.height);
    return 0;
}
int32_t ntg_send_signaling_data(void* h, int64_t chat, const uint8_t* d, size_t n) {
    (void)h; note("signal %lld", (long long)chat);
    for (size_t i = 0; i < n; i++) note(" %d", d[i]);
    note(";");
    return 0;
}
int32_t ntg_stop(void* h, int64_t chat) { (void)h; note("stop %lld;", (long long)chat); return 0; }
int32_t ntg_mute(void* h, int64_t chat, bool* out) { (void)h; (void)chat; *out = true; return 0; }
int32_t ntg_unmute(void* h, int64_t chat, bool* out) { (void)h; (void)chat; *out = false; return 0; }
int32_t ntg_get_emojis_fingerprint(void* h, int64_t chat, char** out) { (void)h; (void)chat; *out = strdup("ab"); return 0; }
int32_t ntg_calls(void* h, ntg_call_info_entry** out, size_t* n) {
    (void)h;
    *out = malloc(2 * sizeof(ntg_call_info_entry));
    (*out)[0] = (ntg_call_info_entry){1000, 0, 1};
    (*out)[1] = (ntg_call_info_entry){-5, 2, 0};
    *n = 2;
    return 0;
}

int32_t ntg_on_frames_callback(instance* h, frames_cb cb, void* ud) { h->frames = cb; h->frames_ud = ud; return 0; }
int32_t ntg_on_signaling_data_callback(instance* h, signaling_cb cb, void* ud) { h->signaling = cb; h->signaling_ud = ud; return 0; }
int32_t ntg_on_connection_change_callback(instance* h, connection_cb cb, void* ud) { h->connection = cb; h->connection_ud = ud; return 0; }
int32_t ntg_on_stream_end_callback(instance* h, stream_end_cb cb, void* ud) { h->stream_end = cb; h->stream_end_ud = ud; return 0; }

static void* fire(void* arg) {
    instance* h = arg;
    h->connection(h, 1000, (ntg_connection_info){1, 1}, h->connection_ud);
    h->connection(h, -7, (ntg_connection_info){4, 0}, h->connection_ud);
    uint8_t sig[] = {9, 8, 7};
    h->signaling(h, 1000, sig, sizeof sig, h->signaling_ud);
    uint8_t a[960], b[4] = {1, 2, 3, 4};
    for (int i = 0; i < 960; i++) a[i] = (uint8_t)i;
    ntg_frame frames[2] = {
        {123456789012LL, a, sizeof a, {1700000000123LL, 0, 0, 0}},
        {-2, b, sizeof b, {42, 3, 640, 480}},
    };
    h->frames(h, 1000, 1, 0, frames, 2, h->frames_ud);
    h->stream_end(h, 1000, 1, 2, h->stream_end_ud);
    if (g_log) g_log((ntg_log_message){4, 2, "fake.c", 42, "hello"}, g_log_ud);
    return NULL;
}

void fake_fire(instance* h, bool other_thread) {
    if (!other_thread) { fire(h); return; }
    pthread_t t;
    pthread_create(&t, NULL, fire, h);
    pthread_join(t, NULL);
}
