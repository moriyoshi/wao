#include "multi_cc.h"
extern "C" int cc2_bump() { return shared_counter(); }
extern "C" int cc2_box() { Box<int>::count += 7; return Box<int>::count; }
