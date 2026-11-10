// Workloads for comparing runtimes. Each mode runs its work n times and
// prints a checksum, so a runtime that skips work is caught.
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "sqlite3-binding.h"

// calls: small non-inlined functions, as interpreters and VMs make.
__attribute__((noinline)) static uint32_t mix(uint32_t a, uint32_t b) { return (a ^ b) * 2654435761u + (a >> 7); }
__attribute__((noinline)) static uint32_t fib(uint32_t n) { return n < 2 ? n : fib(n - 1) + fib(n - 2); }

static uint32_t calls(int n) {
  uint32_t h = 1;
  for (int i = 0; i < n; i++) h = mix(h, fib(20 + (i & 1)));
  return h;
}

// memory: struct and array traffic, where bounds checks dominate.
struct particle {
  float x, y, vx, vy;
  int alive;
};

static uint32_t memory(int n) {
  enum { count = 4096 };
  struct particle *p = calloc(count, sizeof *p);
  uint32_t *grid = calloc(256 * 256, sizeof *grid);
  for (int i = 0; i < count; i++) {
    p[i].x = i % 251;
    p[i].y = i % 241;
    p[i].vx = (i % 7) - 3;
    p[i].vy = (i % 5) - 2;
    p[i].alive = 1;
  }
  uint32_t sum = 0;
  for (int step = 0; step < n; step++) {
    for (int i = 0; i < count; i++) {
      struct particle *q = &p[i];
      q->x += q->vx * 0.5f;
      q->y += q->vy * 0.5f;
      if (q->x < 0 || q->x >= 255) q->vx = -q->vx;
      if (q->y < 0 || q->y >= 255) q->vy = -q->vy;
      unsigned gx = (unsigned)q->x & 255, gy = (unsigned)q->y & 255;
      grid[gy * 256 + gx] += q->alive;
    }
  }
  for (int i = 0; i < 256 * 256; i++) sum = sum * 31 + grid[i];
  free(p);
  free(grid);
  return sum;
}

// vector: loops the compiler vectorizes with -msimd128: float multiply-add,
// byte blending that widens, multiplies and narrows, and integer shifts and
// maxima.
static uint32_t vector(int n) {
  enum { len = 4096 };
  float *x = malloc(len * sizeof *x), *y = malloc(len * sizeof *y);
  uint8_t *src = malloc(len), *dst = malloc(len);
  int32_t *v = malloc(len * sizeof *v);
  for (int i = 0; i < len; i++) {
    x[i] = (float)(i % 97) - 48;
    y[i] = (float)(i % 89);
    src[i] = (uint8_t)(i * 13);
    dst[i] = (uint8_t)(i * 7 + 3);
    v[i] = i * 2654435761u;
  }
  for (int step = 0; step < n; step++) {
    uint8_t alpha = (uint8_t)(step * 29);
    for (int i = 0; i < len; i++) y[i] = y[i] * 0.999f + x[i] * 0.5f;
    for (int i = 0; i < len; i++) dst[i] = (uint8_t)((src[i] * alpha + dst[i] * (255 - alpha)) >> 8);
    for (int i = 0; i < len; i++) {
      int32_t t = v[i] ^ (v[i] >> 3);
      v[i] = t > src[i] ? t : src[i];
    }
  }
  uint32_t sum = 0;
  for (int i = 0; i < len; i++) sum = sum * 31 + (uint32_t)(int32_t)y[i] + dst[i] + (uint32_t)v[i];
  free(x);
  free(y);
  free(src);
  free(dst);
  free(v);
  return sum;
}

// sqlite: an in-memory database with inserts, an index and queries.
static uint32_t sql(int n) {
  sqlite3 *db;
  sqlite3_stmt *ins, *sel;
  uint32_t sum = 0;
  sqlite3_open(":memory:", &db);
  sqlite3_exec(db, "CREATE TABLE t(id INTEGER PRIMARY KEY, k INTEGER, v TEXT); CREATE INDEX tk ON t(k);", 0, 0, 0);
  sqlite3_prepare_v2(db, "INSERT INTO t(k, v) VALUES (?, ?)", -1, &ins, 0);
  sqlite3_prepare_v2(db, "SELECT count(*), sum(length(v)) FROM t WHERE k BETWEEN ? AND ?", -1, &sel, 0);
  char text[64];
  sqlite3_exec(db, "BEGIN", 0, 0, 0);
  for (int i = 0; i < n; i++) {
    snprintf(text, sizeof text, "value-%d-%x", i, i * 2654435761u);
    sqlite3_bind_int(ins, 1, (i * 7919) % 100000);
    sqlite3_bind_text(ins, 2, text, -1, SQLITE_TRANSIENT);
    sqlite3_step(ins);
    sqlite3_reset(ins);
  }
  sqlite3_exec(db, "COMMIT", 0, 0, 0);
  for (int i = 0; i < n / 10; i++) {
    sqlite3_bind_int(sel, 1, i * 37 % 100000);
    sqlite3_bind_int(sel, 2, i * 37 % 100000 + 500);
    if (sqlite3_step(sel) == SQLITE_ROW) sum += sqlite3_column_int(sel, 0) * 3 + sqlite3_column_int(sel, 1);
    sqlite3_reset(sel);
  }
  sqlite3_finalize(ins);
  sqlite3_finalize(sel);
  sqlite3_close(db);
  return sum;
}

int main(int argc, char **argv) {
  if (argc < 3) {
    fprintf(stderr, "usage: bench calls|memory|vector|sqlite|none n\n");
    return 2;
  }
  int n = atoi(argv[2]);
  uint32_t r = 0;
  if (!strcmp(argv[1], "calls")) r = calls(n);
  else if (!strcmp(argv[1], "memory")) r = memory(n);
  else if (!strcmp(argv[1], "vector")) r = vector(n);
  else if (!strcmp(argv[1], "sqlite")) r = sql(n);
  printf("%s %d %u\n", argv[1], n, r);
  return 0;
}
