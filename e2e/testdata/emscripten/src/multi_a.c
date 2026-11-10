// multi_a and its companions exercise symbol resolution across objects.
#include <stdio.h>

struct pair { int a; int b; const char *label; };
typedef int (*fn)(int);

extern int counter;
extern struct pair pairs[3];
extern fn table[2];
extern const char *greeting_tail;
int twice(int);
int from_archive(void);
int cc1_bump(void);
int cc2_bump(void);
int cc1_box(void);
int cc2_box(void);

__attribute__((weak)) int overridden(void) { return 1; }
__attribute__((weak)) int not_overridden(void) { return 10; }
__attribute__((weak)) int never_defined(int);
__attribute__((weak)) int archive_only_if_needed(void);

// This function is never called, so the import it needs must not appear.
int never_provided(void);
int dead_code(void) { return never_provided(); }

__attribute__((constructor(200))) static void ctor_a(void) { puts("ctor 200 in a"); counter += 1; }

int multi_exported(int v) { return v + 1000; }

int main(void) {
  printf("counter=%d\n", counter);
  printf("overridden=%d not_overridden=%d\n", overridden(), not_overridden());
  printf("weak undefined is null=%d\n", never_defined == NULL);
  printf("unreferenced archive member is null=%d\n", archive_only_if_needed == NULL);
  printf("from_archive=%d\n", from_archive());
  for (int i = 0; i < 3; i++) printf("pair %d: %d %d %s\n", i, pairs[i].a, pairs[i].b, pairs[i].label);
  printf("table: %d %d same slot=%d\n", table[0](21), table[1](21), table[0] == twice);
  printf("tail=%s\n", greeting_tail);
  printf("inline statics: %d %d %d\n", cc1_bump(), cc2_bump(), cc1_bump());
  printf("template statics: %d %d\n", cc1_box(), cc2_box());
  return 0;
}
