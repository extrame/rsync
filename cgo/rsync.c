#define RSYNC_LIB_DIR "../.."

#include "rsync.h"
#include <stdlib.h>
#include <string.h>
#include <signal.h>
#include <sys/wait.h>
#include <unistd.h>
#include <errno.h>
#include <setjmp.h>

#ifdef __linux__
#include <sys/syscall.h>
#include <sys/resource.h>
#endif

#define MAX_ARGS 256
#define MAX_EXCLUDES 128

struct gosync_context {
    int verbose;
    int compress;
    int archive;
    int dry_run;
    int delete_mode;
    int update_mode;
    int show_progress;

    char* exclude_patterns[MAX_EXCLUDES];
    char* include_patterns[MAX_EXCLUDES];
    int exclude_count;
    int include_count;

    int exit_code;
    char error_msg[1024];
    pid_t child_pid;
    volatile sig_atomic_t cancelled;
    sigjmp_buf jump_buffer;
};

static void sig_int_handler(int sig) {
    (void)sig;
    sig_longjmp(g_emergency_jump, 1);
}

static sigjmp_buf g_emergency_jump;

static int setup_signals(void) {
    struct sigaction sa;
    memset(&sa, 0, sizeof(sa));
    sa.sa_handler = sig_int_handler;
    sigemptyset(&sa.sa_mask);
    sa.sa_flags = SA_RESTART;

    if (sigaction(SIGINT, &sa, NULL) < 0) return -1;
    if (sigaction(SIGHUP, &sa, NULL) < 0) return -1;
    if (sigaction(SIGTERM, &sa, NULL) < 0) return -1;

    signal(SIGPIPE, SIG_IGN);
#ifdef SIGXFSZ
    signal(SIGXFSZ, SIG_IGN);
#endif

    return 0;
}

static char* find_rsync(void) {
    static char path[1024];
    FILE* fp = popen("which rsync 2>/dev/null", "r");
    if (fp) {
        if (fgets(path, sizeof(path), fp) != NULL) {
            path[strcspn(path, "\n")] = 0;
            pclose(fp);
            if (access(path, X_OK) == 0) return path;
        }
        pclose(fp);
    }
    strcpy(path, "rsync");
    return path;
}

gosync_context* gosync_create(void) {
    gosync_context* ctx = calloc(1, sizeof(gosync_context));
    if (ctx) {
        ctx->verbose = 0;
        ctx->compress = 0;
        ctx->archive = 0;
        ctx->dry_run = 0;
        ctx->delete_mode = 0;
        ctx->update_mode = 0;
        ctx->show_progress = 0;
        ctx->exclude_count = 0;
        ctx->include_count = 0;
        ctx->exit_code = 0;
        ctx->child_pid = 0;
        ctx->cancelled = 0;
        ctx->error_msg[0] = '\0';
    }
    return ctx;
}

void gosync_destroy(gosync_context* ctx) {
    if (ctx) {
        for (int i = 0; i < ctx->exclude_count; i++) {
            free(ctx->exclude_patterns[i]);
        }
        for (int i = 0; i < ctx->include_count; i++) {
            free(ctx->include_patterns[i]);
        }
        free(ctx);
    }
}

int gosync_set_verbose(gosync_context* ctx, int level) {
    if (!ctx) return -1;
    ctx->verbose = level;
    return 0;
}

int gosync_set_compress(gosync_context* ctx, int enable) {
    if (!ctx) return -1;
    ctx->compress = enable;
    return 0;
}

int gosync_set_archive(gosync_context* ctx, int enable) {
    if (!ctx) return -1;
    ctx->archive = enable;
    return 0;
}

int gosync_set_dry_run(gosync_context* ctx, int enable) {
    if (!ctx) return -1;
    ctx->dry_run = enable;
    return 0;
}

int gosync_set_delete(gosync_context* ctx, int enable) {
    if (!ctx) return -1;
    ctx->delete_mode = enable;
    return 0;
}

int gosync_set_update(gosync_context* ctx, int enable) {
    if (!ctx) return -1;
    ctx->update_mode = enable;
    return 0;
}

int gosync_set_progress(gosync_context* ctx, int enable) {
    if (!ctx) return -1;
    ctx->show_progress = enable;
    return 0;
}

int gosync_add_exclude(gosync_context* ctx, const char* pattern) {
    if (!ctx || !pattern || ctx->exclude_count >= MAX_EXCLUDES) return -1;
    ctx->exclude_patterns[ctx->exclude_count++] = strdup(pattern);
    return 0;
}

int gosync_add_include(gosync_context* ctx, const char* pattern) {
    if (!ctx || !pattern || ctx->include_count >= MAX_EXCLUDES) return -1;
    ctx->include_patterns[ctx->include_count++] = strdup(pattern);
    return 0;
}

const char* gosync_get_error(gosync_context* ctx) {
    return ctx ? ctx->error_msg : "NULL context";
}

int gosync_get_exit_code(gosync_context* ctx) {
    return ctx ? ctx->exit_code : -1;
}

void gosync_cancel(gosync_context* ctx) {
    if (ctx && ctx->child_pid > 0) {
        ctx->cancelled = 1;
        kill(ctx->child_pid, SIGINT);
    }
}

static int build_argv(gosync_context* ctx, const char* source, const char* dest, char*** argv_out) {
    int argc = 0;
    char** argv = malloc(MAX_ARGS * sizeof(char*));
    if (!argv) return -1;

    argv[argc++] = "rsync";

    for (int i = 0; i < ctx->verbose && argc < MAX_ARGS - 10; i++) {
        argv[argc++] = "-v";
    }

    if (ctx->compress && argc < MAX_ARGS - 10) argv[argc++] = "-z";
    if (ctx->archive && argc < MAX_ARGS - 10) argv[argc++] = "-a";
    if (ctx->dry_run && argc < MAX_ARGS - 10) argv[argc++] = "-n";
    if (ctx->update_mode && argc < MAX_ARGS - 10) argv[argc++] = "-u";
    if (ctx->delete_mode && argc < MAX_ARGS - 10) argv[argc++] = "--delete";
    if (ctx->show_progress && argc < MAX_ARGS - 10) argv[argc++] = "-P";

    for (int i = 0; i < ctx->exclude_count && argc < MAX_ARGS - 4; i++) {
        argv[argc++] = "--exclude";
        argv[argc++] = ctx->exclude_patterns[i];
    }

    for (int i = 0; i < ctx->include_count && argc < MAX_ARGS - 4; i++) {
        argv[argc++] = "--include";
        argv[argc++] = ctx->include_patterns[i];
    }

    argv[argc++] = "--";
    argv[argc++] = (char*)source;
    argv[argc++] = (char*)dest;
    argv[argc++] = NULL;

    *argv_out = argv;
    return argc;
}

int gosync_sync(gosync_context* ctx, const char* source, const char* dest) {
    if (!ctx || !source || !dest) return -1;

    char* rsync_path = find_rsync();
    char** argv = NULL;
    int argc = build_argv(ctx, source, dest, &argv);
    if (argc < 0) return -1;

    setup_signals();

    pid_t pid = fork();
    if (pid == -1) {
        snprintf(ctx->error_msg, sizeof(ctx->error_msg), "fork failed: %s", strerror(errno));
        free(argv);
        return -1;
    }

    if (pid == 0) {
        execv(rsync_path, argv);
        _exit(127);
    }

    ctx->child_pid = pid;
    free(argv);

    int status;
    while (waitpid(pid, &status, 0) == -1) {
        if (errno != EINTR) break;
    }

    ctx->child_pid = 0;

    if (WIFEXITED(status)) {
        ctx->exit_code = WEXITSTATUS(status);
    } else {
        ctx->exit_code = -1;
    }

    return ctx->exit_code;
}

const char* gosync_version(void) {
    static char version[256];
    FILE* fp = popen("rsync --version 2>/dev/null | head -1", "r");
    if (fp) {
        if (fgets(version, sizeof(version), fp) != NULL) {
            version[strcspn(version, "\n")] = 0;
            pclose(fp);
            return version;
        }
        pclose(fp);
    }
    return "rsync unknown";
}

int gosync_protocol_version(void) {
    static int proto = 0;
    if (proto == 0) {
        FILE* fp = popen("rsync --version 2>/dev/null | grep 'protocol' | awk '{print $NF}'", "r");
        if (fp) {
            char buf[32];
            if (fgets(buf, sizeof(buf), fp) != NULL) {
                proto = atoi(buf);
            }
            pclose(fp);
        }
        if (proto == 0) proto = 31;
    }
    return proto;
}
