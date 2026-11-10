// Calls made inside a function that calls setjmp go through invoke_*
// imports; this measures their cost against plain calls.
#include <setjmp.h>
#include <stdio.h>
#include <stdlib.h>

__attribute__((noinline)) int step(int x) { return x * 3 + 1; }
// An unknown callee might longjmp, so calls through it need invoke_*.
int (*volatile callee)(int) = step;

__attribute__((noinline)) static int plain(int n) {
  int s = 0;
  for (int i = 0; i < n; i++) s = callee(s ^ i);
  return s;
}

__attribute__((noinline)) static int guarded(int n) {
  jmp_buf env;
  volatile int s = 0;
  if (setjmp(env)) return -1;
  for (int i = 0; i < n; i++) s = callee(s ^ i);
  return s;
}

int main(int argc, char **argv) {
  int n = argc > 2 ? atoi(argv[2]) : 1000000;
  int r = argv[1][0] == 'g' ? guarded(n) : plain(n);
  printf("%s %d %d\n", argv[1], n, r);
  return 0;
}
