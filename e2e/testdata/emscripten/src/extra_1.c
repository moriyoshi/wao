#include <stdio.h>
__attribute__((constructor(150))) static void ctor_member(void) { puts("ctor 150 in a pulled member"); }
int from_archive(void) { return 77; }
