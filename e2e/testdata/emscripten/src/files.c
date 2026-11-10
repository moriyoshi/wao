// files exercises the file-system system calls.
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

int main(void) {
  if (mkdir("/tmp/wao", 0755) != 0 && errno != EEXIST) { perror("mkdir"); return 1; }
  FILE *f = fopen("/tmp/wao/a.txt", "w+");
  if (!f) { perror("fopen"); return 2; }
  fputs("first line\nsecond line\n", f);
  fflush(f);
  fseek(f, 6, SEEK_SET);
  char buf[32] = {0};
  fgets(buf, sizeof buf, f);
  printf("after seek: %s", buf);
  fclose(f);

  struct stat st;
  if (stat("/tmp/wao/a.txt", &st) != 0) { perror("stat"); return 3; }
  printf("size=%lld regular=%d\n", (long long)st.st_size, S_ISREG(st.st_mode));

  int fd = open("/tmp/wao/a.txt", O_RDWR);
  if (ftruncate(fd, 5) != 0) { perror("ftruncate"); return 4; }
  char data[8] = {0};
  printf("pread=%d ", (int)pread(fd, data, 7, 0));
  printf("data=%s\n", data);
  close(fd);

  if (rename("/tmp/wao/a.txt", "/tmp/wao/b.txt") != 0) { perror("rename"); return 5; }
  DIR *d = opendir("/tmp/wao");
  struct dirent *e;
  while ((e = readdir(d))) {
    if (strcmp(e->d_name, ".") && strcmp(e->d_name, "..")) printf("entry: %s\n", e->d_name);
  }
  closedir(d);

  char cwd[64];
  chdir("/tmp/wao");
  printf("cwd=%s\n", getcwd(cwd, sizeof cwd));
  printf("access=%d\n", access("b.txt", R_OK));
  unlink("b.txt");
  errno = 0;
  printf("open missing=%d errno=%s\n", open("b.txt", O_RDONLY), strerror(errno));
  chdir("/");
  rmdir("/tmp/wao");
  printf("gone=%d\n", access("/tmp/wao", F_OK));
  return 0;
}
