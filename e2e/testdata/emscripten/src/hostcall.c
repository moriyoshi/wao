// hostcall uses functions the embedding program supplies.
#include <stdint.h>
#include <stdio.h>
#include <emscripten/emscripten.h>

extern int32_t host_add(int32_t a, int32_t b);
extern double host_scale(double v, float f, int64_t n);
extern void host_log(const char *s, int32_t n);
extern int32_t host_reenter(int32_t v);

EMSCRIPTEN_KEEPALIVE int32_t guest_double(int32_t v) { return v * 2; }

int main(void) {
  printf("add=%d\n", host_add(40, 2));
  printf("scale=%.2f\n", host_scale(1.5, 2.0f, 3));
  host_log("from guest", 10);
  printf("reenter=%d\n", host_reenter(21));
  return 0;
}
