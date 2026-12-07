/* macOS, inserted with libfaketime: CPython takes timed-wait deadlines from the frozen wall clock,
 * so make them relative to that clock again (libfaketime does this itself only on Linux). */
#include <pthread.h>
#include <time.h>

static int hs_cond_timedwait(pthread_cond_t *restrict cond, pthread_mutex_t *restrict mutex,
                             const struct timespec *restrict abstime) {
    struct timespec now, rel;
    clock_gettime(CLOCK_REALTIME, &now);
    rel.tv_sec = abstime->tv_sec - now.tv_sec;
    rel.tv_nsec = abstime->tv_nsec - now.tv_nsec;
    if (rel.tv_nsec < 0) {
        rel.tv_nsec += 1000000000L;
        rel.tv_sec -= 1;
    }
    if (rel.tv_sec < 0) {
        rel.tv_sec = 0;
        rel.tv_nsec = 0;
    }
    return pthread_cond_timedwait_relative_np(cond, mutex, &rel);
}

__attribute__((used)) static struct {
    const void *replacement;
    const void *replacee;
} interpose_cond_timedwait __attribute__((section("__DATA,__interpose"))) = {
    (const void *)hs_cond_timedwait, (const void *)pthread_cond_timedwait};
