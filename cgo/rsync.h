#ifndef GOSYNC_RSYNC_H
#define GOSYNC_RSYNC_H

#ifdef __cplusplus
extern "C" {
#endif

typedef struct gosync_context gosync_context;
typedef struct gosync_options gosync_options;
typedef struct gosync_progress gosync_progress;

gosync_context* gosync_create(void);
void gosync_destroy(gosync_context* ctx);

int gosync_set_verbose(gosync_context* ctx, int level);
int gosync_set_compress(gosync_context* ctx, int enable);
int gosync_set_archive(gosync_context* ctx, int enable);
int gosync_set_dry_run(gosync_context* ctx, int enable);
int gosync_set_delete(gosync_context* ctx, int enable);
int gosync_set_update(gosync_context* ctx, int enable);
int gosync_set_progress(gosync_context* ctx, int enable);

int gosync_add_exclude(gosync_context* ctx, const char* pattern);
int gosync_add_include(gosync_context* ctx, const char* pattern);

int gosync_sync(gosync_context* ctx, const char* source, const char* dest);
const char* gosync_get_error(gosync_context* ctx);
int gosync_get_exit_code(gosync_context* ctx);

void gosync_cancel(gosync_context* ctx);

const char* gosync_version(void);
int gosync_protocol_version(void);

#ifdef __cplusplus
}
#endif

#endif
