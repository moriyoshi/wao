// SIMD (-msimd128): intrinsics across the lane shapes, and loops the compiler
// vectorizes on its own. Node's output under Emscripten's glue is the
// reference.
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <wasm_simd128.h>

static void show(const char *name, v128_t v) {
  uint8_t b[16];
  wasm_v128_store(b, v);
  printf("%-24s", name);
  for (int i = 0; i < 16; i++) printf("%02x", b[i]);
  printf("\n");
}

static void showf(const char *name, v128_t v) {
  printf("%-24s%g %g %g %g\n", name, wasm_f32x4_extract_lane(v, 0), wasm_f32x4_extract_lane(v, 1),
         wasm_f32x4_extract_lane(v, 2), wasm_f32x4_extract_lane(v, 3));
}

static void showd(const char *name, v128_t v) {
  printf("%-24s%.17g %.17g\n", name, wasm_f64x2_extract_lane(v, 0), wasm_f64x2_extract_lane(v, 1));
}

// Values the compiler cannot fold, so the operations run in the guest.
static volatile int seed = 7;

static v128_t bytes(int k) {
  uint8_t b[16];
  for (int i = 0; i < 16; i++) b[i] = (uint8_t)(seed * (i + k) * 37 + i * i * k);
  return wasm_v128_load(b);
}

static float data[1027], out[1027];
static int32_t ints[1027];
static uint8_t pixels[4099];

int main(void) {
  v128_t a = bytes(1), b = bytes(2), c = bytes(3);
  show("and", wasm_v128_and(a, b));
  show("andnot", wasm_v128_andnot(a, b));
  show("bitselect", wasm_v128_bitselect(a, b, c));
  printf("any_true %d all_true %d %d %d %d\n", wasm_v128_any_true(a), wasm_i8x16_all_true(a), wasm_i16x8_all_true(a),
         wasm_i32x4_all_true(a), wasm_i64x2_all_true(a));
  printf("bitmask %x %x %x %x\n", wasm_i8x16_bitmask(a), wasm_i16x8_bitmask(b), wasm_i32x4_bitmask(c),
         wasm_i64x2_bitmask(a));

  show("i8x16.add", wasm_i8x16_add(a, b));
  show("i8x16.sub", wasm_i8x16_sub(a, b));
  show("i8x16.add_sat", wasm_i8x16_add_sat(a, b));
  show("u8x16.sub_sat", wasm_u8x16_sub_sat(a, b));
  show("i8x16.min", wasm_i8x16_min(a, b));
  show("u8x16.max", wasm_u8x16_max(a, b));
  show("u8x16.avgr", wasm_u8x16_avgr(a, b));
  show("i8x16.abs", wasm_i8x16_abs(a));
  show("i8x16.popcnt", wasm_i8x16_popcnt(a));
  show("i8x16.shl", wasm_i8x16_shl(a, seed - 4));
  show("i8x16.shr", wasm_i8x16_shr(a, seed - 5));
  show("u8x16.shr", wasm_u8x16_shr(a, seed - 5));
  show("i8x16.lt", wasm_i8x16_lt(a, b));
  show("u8x16.ge", wasm_u8x16_ge(a, b));
  show("i8x16.eq", wasm_i8x16_eq(a, wasm_i8x16_shuffle(a, b, 0, 17, 2, 19, 4, 21, 6, 23, 8, 25, 10, 27, 12, 29, 14, 31)));
  show("shuffle", wasm_i8x16_shuffle(a, b, 31, 0, 1, 2, 16, 17, 18, 19, 7, 6, 5, 4, 8, 9, 10, 11));
  show("swizzle", wasm_i8x16_swizzle(a, wasm_u8x16_shr(b, 3)));
  show("narrow", wasm_i8x16_narrow_i16x8(a, b));
  show("u8 narrow", wasm_u8x16_narrow_i16x8(a, b));

  show("i16x8.mul", wasm_i16x8_mul(a, b));
  show("i16x8.q15mulr", wasm_i16x8_q15mulr_sat(a, b));
  show("i16x8.extmul", wasm_i16x8_extmul_high_i8x16(a, b));
  show("u16x8.extadd", wasm_u16x8_extadd_pairwise_u8x16(a));
  show("i16x8.extend", wasm_i16x8_extend_low_i8x16(c));
  show("i16x8.shr", wasm_i16x8_shr(a, seed));
  show("u16x8.min", wasm_u16x8_min(a, c));
  show("i16x8.gt", wasm_i16x8_gt(a, c));

  show("i32x4.mul", wasm_i32x4_mul(a, b));
  show("i32x4.dot", wasm_i32x4_dot_i16x8(a, b));
  show("i32x4.shl", wasm_i32x4_shl(a, seed + 20));
  show("i32x4.shr", wasm_i32x4_shr(a, seed + 3));
  show("u32x4.shr", wasm_u32x4_shr(a, seed + 3));
  show("i32x4.max", wasm_i32x4_max(a, b));
  show("u32x4.lt", wasm_u32x4_lt(a, b));
  show("u32x4.extend", wasm_u32x4_extend_high_u16x8(b));

  show("i64x2.add", wasm_i64x2_add(a, b));
  show("i64x2.mul", wasm_i64x2_mul(a, b));
  show("i64x2.neg", wasm_i64x2_neg(a));
  show("i64x2.abs", wasm_i64x2_abs(b));
  show("i64x2.shr", wasm_i64x2_shr(a, seed + 30));
  show("i64x2.lt", wasm_i64x2_lt(a, b));
  show("i64x2.extmul", wasm_i64x2_extmul_low_i32x4(a, b));

  v128_t f = wasm_f32x4_make(1.5f, -2.25f, NAN, 1e30f);
  v128_t g = wasm_f32x4_make(-0.0f, 3.5f, 1.0f, INFINITY);
  showf("f32x4.add", wasm_f32x4_add(f, g));
  showf("f32x4.div", wasm_f32x4_div(f, g));
  showf("f32x4.min", wasm_f32x4_min(f, g));
  showf("f32x4.pmax", wasm_f32x4_pmax(f, g));
  showf("f32x4.sqrt", wasm_f32x4_sqrt(wasm_f32x4_abs(f)));
  showf("f32x4.nearest", wasm_f32x4_nearest(wasm_f32x4_mul(f, wasm_f32x4_splat(seed))));
  showf("f32x4.floor", wasm_f32x4_floor(f));
  show("f32x4.le", wasm_f32x4_le(f, g));
  show("trunc_sat", wasm_i32x4_trunc_sat_f32x4(wasm_f32x4_mul(f, g)));
  show("u trunc_sat", wasm_u32x4_trunc_sat_f32x4(f));
  showf("convert", wasm_f32x4_convert_u32x4(a));
  v128_t d = wasm_f64x2_make(2.5, -1e300), e = wasm_f64x2_make(0.1, 1e10);
  showd("f64x2.mul", wasm_f64x2_mul(d, e));
  showd("f64x2.max", wasm_f64x2_max(d, e));
  showd("f64x2.ceil", wasm_f64x2_ceil(wasm_f64x2_div(d, e)));
  showd("promote", wasm_f64x2_promote_low_f32x4(f));
  showf("demote", wasm_f32x4_demote_f64x2_zero(d));
  showd("convert_low", wasm_f64x2_convert_low_i32x4(a));
  show("trunc_sat_zero", wasm_i32x4_trunc_sat_f64x2_zero(d));

  uint8_t buffer[32];
  for (int i = 0; i < 32; i++) buffer[i] = (uint8_t)(i * seed);
  show("load8x8", wasm_i16x8_load8x8(buffer + 3));
  show("load32_splat", wasm_v128_load32_splat(buffer + 5));
  show("load64_zero", wasm_v128_load64_zero(buffer + 1));
  show("load16_lane", wasm_v128_load16_lane(buffer + 9, a, 5));
  wasm_v128_store32_lane(buffer + 2, b, 3);
  wasm_v128_store(buffer + 13, wasm_i8x16_replace_lane(c, 7, (int8_t)seed));
  show("stores", wasm_v128_load(buffer + 8));
  printf("lanes %d %u %d %lld\n", wasm_i8x16_extract_lane(a, 9), wasm_u16x8_extract_lane(b, 3),
         wasm_i32x4_extract_lane(c, 2), (long long)wasm_i64x2_extract_lane(a, 1));

  // Loops the compiler vectorizes.
  for (int i = 0; i < 1027; i++) {
    data[i] = sinf(i * 0.01f) * seed;
    ints[i] = i * seed - 3000;
  }
  for (int i = 0; i < 4099; i++) pixels[i] = (uint8_t)(i * 13 + seed);
  float sum = 0;
  for (int i = 0; i < 1027; i++) {
    out[i] = data[i] * 1.5f + 0.25f;
    sum += out[i];
  }
  int64_t total = 0;
  int32_t maximum = INT32_MIN;
  for (int i = 0; i < 1027; i++) {
    total += ints[i] * ints[i];
    if (ints[i] > maximum) maximum = ints[i];
  }
  uint32_t histogram = 0;
  for (int i = 0; i < 4099; i++) histogram += pixels[i] > 128 ? pixels[i] - 128 : 0;
  printf("loops %.3f %lld %d %u\n", sum, (long long)total, maximum, histogram);
  return 0;
}
