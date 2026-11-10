#include "multi_cc.h"
extern "C" int cc1_bump() { return shared_counter(); }
extern "C" int cc1_box() { Box<int>::count += 5; return Box<int>::count; }
