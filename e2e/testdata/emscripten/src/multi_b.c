#include <stdio.h>

struct pair { int a; int b; const char *label; };
typedef int (*fn)(int);

int counter = 40;
static const char greeting[] = "hello from data";
const char *greeting_tail = greeting + 6;

struct pair pairs[3] = {{1, 2, "one"}, {3, 4, greeting + 11}, {5, 6, "three"}};

int overridden(void) { return 2; }
int twice(int v) { return v * 2; }
static int thrice(int v) { return v * 3; }
int (*table[2])(int) = {twice, thrice};

__attribute__((constructor(100))) static void ctor_early(void) { puts("ctor 100 in b"); counter = 41; }
__attribute__((constructor(300))) static void ctor_late(void) { puts("ctor 300 in b"); counter *= 2; }
