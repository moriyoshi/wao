// setjmp and longjmp, which Emscripten lowers to invoke_* imports and a
// longjmp the glue throws.
#include <setjmp.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static jmp_buf top;
static int depth_reached;

__attribute__((noinline)) static void dive(int n) {
  depth_reached = n;
  if (n == 0) longjmp(top, 42);
  dive(n - 1);
  printf("never: %d\n", n);
}

// A setjmp whose longjmp passes 0, which setjmp sees as 1.
__attribute__((noinline)) static int zero(void) {
  jmp_buf env;
  volatile int calls = 0;
  int r = setjmp(env);
  calls++;
  if (r == 0) longjmp(env, 0);
  return r * 100 + calls;
}

// Nested setjmp: the inner one is gone when the outer catches.
static jmp_buf outer_env;

__attribute__((noinline)) static int inner(int x) {
  jmp_buf env;
  int r = setjmp(env);
  if (r == 0) {
    if (x > 2) longjmp(outer_env, x);
    longjmp(env, x + 10);
  }
  return r;
}

__attribute__((noinline)) static int outer(int x) {
  int r = setjmp(outer_env);
  if (r != 0) return -r;
  return inner(x);
}

// A longjmp through a function pointer, out of a callback.
typedef void (*callback)(jmp_buf *, int);

__attribute__((noinline)) static void jumper(jmp_buf *env, int v) { longjmp(*env, v); }

__attribute__((noinline)) static void run_callback(callback cb, jmp_buf *env, int v) {
  char *p = malloc(16);
  strcpy(p, "callback");
  cb(env, v);
  free(p);
}

// Repeated setjmp in a loop, as an error-recovery loop does.
__attribute__((noinline)) static int retry(void) {
  jmp_buf env;
  volatile int attempts = 0;
  volatile int total = 0;
  if (setjmp(env) != 0) {
    total += attempts;
  }
  attempts++;
  if (attempts < 5) {
    jumper(&env, attempts);
  }
  return total;
}

// A stack buffer before the jump shows the C stack pointer is restored.
__attribute__((noinline)) static int stack_use(int n) {
  volatile char buf[4096];
  memset((char *)buf, n, sizeof buf);
  if (n == 0) longjmp(top, 7);
  return stack_use(n - 1) + buf[17];
}

int main(void) {
  int r = setjmp(top);
  if (r == 0) {
    dive(20);
  }
  printf("dive: %d at depth %d\n", r, depth_reached);
  printf("zero: %d\n", zero());
  printf("inner: %d\n", outer(1));
  printf("outer: %d\n", outer(5));
  jmp_buf env;
  volatile int v = setjmp(env);
  if (v == 0) run_callback(jumper, &env, 9);
  printf("callback: %d\n", v);
  printf("retry: %d\n", retry());
  char *before = malloc(1);
  for (int i = 0; i < 3; i++) {
    int s = setjmp(top);
    if (s == 0) stack_use(20);
    printf("stack: %d\n", s);
  }
  char *after = malloc(1);
  printf("heap intact: %d\n", after != NULL && before != NULL);
  return 0;
}
