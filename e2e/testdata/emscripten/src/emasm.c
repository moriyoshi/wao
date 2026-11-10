// emasm embeds JavaScript, which wao must refuse.
#include <emscripten/em_asm.h>
int main(void) { return EM_ASM_INT({ return 1 + 1; }); }
