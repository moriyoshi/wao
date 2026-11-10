// emjs embeds a JavaScript function, which wao must refuse.
#include <emscripten/em_js.h>
EM_JS(int, js_add, (int a, int b), { return a + b; });
int main(void) { return js_add(1, 2); }
