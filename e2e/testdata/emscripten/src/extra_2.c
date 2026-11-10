#include <stdio.h>
__attribute__((constructor(160))) static void ctor_unused(void) { puts("BUG: ctor in an unused member ran"); }
int archive_only_if_needed(void) { return 1; }
