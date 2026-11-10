// hello exercises stdio, arguments, the environment and the exit status.
#include <stdio.h>
#include <stdlib.h>

extern char **environ;

int main(int argc, char **argv) {
  printf("hello, %s\n", argc > 1 ? argv[1] : "world");
  for (int i = 0; i < argc; i++) {
    printf("argv[%d]=%s\n", i, argv[i]);
  }
  printf("WAO_TEST=%s\n", getenv("WAO_TEST") ? getenv("WAO_TEST") : "(unset)");
  printf("float %.3f %g %e\n", 3.14159, 1e21, 0.5);
  fprintf(stderr, "to stderr\n");
  char line[64];
  if (fgets(line, sizeof line, stdin)) {
    printf("read: %s", line);
  }
  fflush(stdout);
  if (argc > 3) exit(atoi(argv[3]));
  return argc > 2 ? atoi(argv[2]) : 0;
}
