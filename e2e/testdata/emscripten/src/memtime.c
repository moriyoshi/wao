// memtime exercises heap growth and the time functions.
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/time.h>
#include <time.h>
#include <unistd.h>

int main(void) {
  static volatile unsigned char *blocks[64];
  unsigned long total = 0;
  for (int i = 0; i < 64; i++) {
    blocks[i] = malloc(1 << 20);
    if (!blocks[i]) { puts("malloc failed"); return 1; }
    memset((void *)blocks[i], i, 1 << 20);
  }
  for (int i = 0; i < 64; i++) total += blocks[i][1000] + blocks[i][(1 << 20) - 1];
  printf("total=%lu\n", total);

  struct timespec a, b;
  clock_gettime(CLOCK_MONOTONIC, &a);
  usleep(2000);
  clock_gettime(CLOCK_MONOTONIC, &b);
  printf("monotonic advanced=%d\n", (b.tv_sec - a.tv_sec) * 1000000000LL + b.tv_nsec - a.tv_nsec >= 1000000);

  struct timeval tv;
  gettimeofday(&tv, NULL);
  printf("sane wall clock=%d\n", tv.tv_sec > 1600000000);

  time_t t = 86400 * 365;
  struct tm g, l, *r = gmtime_r(&t, &g);
  char out[64];
  strftime(out, sizeof out, "%Y-%m-%d %H:%M:%S", r);
  printf("gmtime=%s\n", out);
  printf("timegm=%lld\n", (long long)timegm(&g));
  localtime_r(&t, &l);
  printf("mktime roundtrip=%d\n", mktime(&l) == t);
  return 0;
}
