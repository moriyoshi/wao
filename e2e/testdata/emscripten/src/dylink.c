// A dynamically linked main module (-sMAIN_MODULE=2): position-independent
// code whose static pointers are relocated at startup, with callbacks a host
// places in the function table.
#include <emscripten.h>
#include <setjmp.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static const char *names[] = {"zero", "one", "two", "three"};
static int square(int x) { return x * x; }
static int negate(int x) { return -x; }
// An exported function's address goes through GOT.func in PIC code.
int triple(int x) { return 3 * x; }
static int (*const ops[])(int) = {square, negate, triple};

struct entry {
  const char *name;
  int *counter;
};
static int hits;
static struct entry table[] = {{"hits", &hits}};

typedef int (*binary)(int, int);
static binary callback;
static jmp_buf recover;

EMSCRIPTEN_KEEPALIVE void set_callback(binary cb) { callback = cb; }

EMSCRIPTEN_KEEPALIVE int apply(int a, int b) {
  if (setjmp(recover) != 0) return -1;
  if (!callback) return 0;
  return callback(a, b);
}

// Called back from the host's callback to abandon apply.
EMSCRIPTEN_KEEPALIVE void bail(void) { longjmp(recover, 1); }

int main(int argc, char **argv) {
  for (int i = 0; i < 4; i++) printf("%s ", names[i]);
  printf("\n");
  for (int i = 0; i < 3; i++) printf("op%d(7) = %d\n", i, ops[i](7));
  int (*volatile direct)(int) = triple;
  printf("direct = %d\n", direct(5));
  (*table[0].counter)++;
  printf("%s = %d\n", table[0].name, hits);
  char *heap = malloc(100);
  strcpy(heap, "heap");
  printf("%s %d\n", heap, argc);
  free(heap);
  return 0;
}
