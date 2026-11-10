// sql drives SQLite through a file database and prints every result.
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "sqlite3-binding.h"

static int print_row(void *unused, int n, char **values, char **names) {
  for (int i = 0; i < n; i++) printf("%s%s=%s", i ? " " : "", names[i], values[i] ? values[i] : "NULL");
  putchar('\n');
  return 0;
}

static void exec(sqlite3 *db, const char *sql) {
  char *error = NULL;
  if (sqlite3_exec(db, sql, print_row, NULL, &error) != SQLITE_OK) {
    printf("error: %s\nin: %s\n", error, sql);
    exit(1);
  }
}

static void bulk_insert(sqlite3 *db) {
  sqlite3_stmt *stmt;
  exec(db, "BEGIN");
  sqlite3_prepare_v2(db, "INSERT INTO items(id, grp, price, name) VALUES (?, ?, ?, ?)", -1, &stmt, NULL);
  for (int i = 1; i <= 20000; i++) {
    char name[32];
    snprintf(name, sizeof name, "item-%05d", (i * 7919) % 20011);
    sqlite3_bind_int(stmt, 1, i);
    sqlite3_bind_int(stmt, 2, i % 17);
    sqlite3_bind_double(stmt, 3, (i % 1000) * 1.25);
    sqlite3_bind_text(stmt, 4, name, -1, SQLITE_TRANSIENT);
    if (sqlite3_step(stmt) != SQLITE_DONE) { puts(sqlite3_errmsg(db)); exit(1); }
    sqlite3_reset(stmt);
  }
  sqlite3_finalize(stmt);
  exec(db, "COMMIT");
}

int main(void) {
  sqlite3 *db;
  printf("version %s\n", sqlite3_libversion());
  if (sqlite3_open("/tmp/test.db", &db) != SQLITE_OK) { puts(sqlite3_errmsg(db)); return 1; }
  exec(db, "PRAGMA journal_mode=DELETE");
  exec(db, "CREATE TABLE items(id INTEGER PRIMARY KEY, grp INT, price REAL, name TEXT)");
  bulk_insert(db);
  exec(db, "CREATE INDEX items_grp ON items(grp, price)");
  exec(db, "SELECT grp, count(*) n, round(sum(price), 2) total, min(name) first FROM items GROUP BY grp ORDER BY total DESC LIMIT 5");
  exec(db, "SELECT count(*) FROM items a JOIN items b ON a.grp = b.grp AND a.id = b.id + 17 WHERE a.price > 900");
  exec(db, "WITH RECURSIVE c(x, y) AS (SELECT 1, 1 UNION ALL SELECT x + 1, y * 3 % 10007 FROM c WHERE x < 5000) SELECT sum(y), max(y) FROM c");
  exec(db, "SELECT printf('%.6f %e %05d %s', 3.14159265, 1234.5, 42, hex(x'cafe')), abs(-7), length('héllo'), upper('abc')");
  exec(db, "SELECT strftime('%Y-%m-%d %H:%M:%S', 86400 * 365 * 30, 'unixepoch'), julianday('2000-01-01')");
  exec(db, "BEGIN; UPDATE items SET price = price * 2 WHERE grp = 3; ROLLBACK");
  exec(db, "DELETE FROM items WHERE id % 2 = 0");
  exec(db, "SELECT count(*), round(avg(price), 4) FROM items");
  exec(db, "CREATE VIRTUAL TABLE docs USING fts5(body)");
  exec(db, "INSERT INTO docs VALUES ('the quick brown fox'), ('jumps over the lazy dog'), ('a quick look at wasm')");
  exec(db, "SELECT body FROM docs WHERE docs MATCH 'quick' ORDER BY rowid");
  exec(db, "VACUUM");
  exec(db, "PRAGMA integrity_check");
  sqlite3_close(db);

  if (sqlite3_open("/tmp/test.db", &db) != SQLITE_OK) { puts(sqlite3_errmsg(db)); return 2; }
  exec(db, "SELECT count(*), sum(id) FROM items");
  sqlite3_close(db);
  FILE *f = fopen("/tmp/test.db", "rb");
  fseek(f, 0, SEEK_END);
  printf("database is %s\n", ftell(f) > 4096 ? "non-trivial" : "tiny");
  fclose(f);
  puts("done");
  return 0;
}
