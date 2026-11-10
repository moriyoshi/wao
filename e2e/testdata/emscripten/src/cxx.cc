// cxx exercises the C++ standard library without exceptions.
#include <algorithm>
#include <iostream>
#include <map>
#include <string>
#include <vector>

struct Registered {
  Registered() { std::cout << "constructed before main\n"; }
  ~Registered() { std::cout << "destroyed at exit\n"; }
} registered;

int main() {
  std::map<std::string, int> m;
  std::vector<std::string> words{"delta", "alpha", "charlie", "bravo"};
  for (size_t i = 0; i < words.size(); i++) m[words[i]] = i;
  std::sort(words.begin(), words.end());
  for (auto &w : words) std::cout << w << "=" << m[w] << "\n";
  return 0;
}
