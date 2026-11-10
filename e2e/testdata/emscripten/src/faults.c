// faults ends in the way its argument selects.
#include <assert.h>
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int deep(int n) {
  volatile char pad[512];
  pad[0] = n;
  return n == 0 ? pad[0] : deep(n + 1) + pad[0];
}

int main(int argc, char **argv) {
  const char *what = argc > 1 ? argv[1] : "";
  puts("started");
  fflush(stdout);
  if (!strcmp(what, "efault")) {
    errno = 0;
    long written = write(1, (const void *)0xfffffff0, 16);
    printf("write=%ld errno=%s\n", written, strerror(errno));
    return 0;
  }
  if (!strcmp(what, "abort")) abort();
  if (!strcmp(what, "assert")) assert(argc == 99);
  if (!strcmp(what, "memory")) *(volatile int *)0xfffffff0 = 1;
  if (!strcmp(what, "stack")) return deep(1);
  if (!strcmp(what, "indirect")) {
    void (*volatile fn)(void) = (void (*)(void))(long)12345;
    fn();
  }
  return 0;
}
