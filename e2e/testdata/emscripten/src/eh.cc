// C++ exceptions under Emscripten's JavaScript-based scheme (-fexceptions).
#include <cstdio>
#include <exception>
#include <memory>
#include <stdexcept>
#include <string>
#include <vector>

struct Tracer {
  const char *name;
  explicit Tracer(const char *n) : name(n) { std::printf("enter %s\n", name); }
  ~Tracer() { std::printf("leave %s\n", name); }
};

struct Base : std::exception {
  int code;
  explicit Base(int c) : code(c) {}
  const char *what() const noexcept override { return "base"; }
};
struct Derived : Base {
  explicit Derived(int c) : Base(c) {}
  const char *what() const noexcept override { return "derived"; }
};

__attribute__((noinline)) static void thrower(int kind) {
  Tracer t("thrower");
  switch (kind) {
  case 0: throw 42;
  case 1: throw std::runtime_error("runtime");
  case 2: throw Derived(7);
  case 3: throw std::string("string");
  case 4: throw 2.5;
  }
}

__attribute__((noinline)) static void middle(int kind) {
  Tracer t("middle");
  std::vector<int> v(100, kind);
  thrower(kind);
}

static void classify(int kind) {
  try {
    middle(kind);
  } catch (int i) {
    std::printf("int %d\n", i);
  } catch (const Base &b) {
    std::printf("Base %s %d\n", b.what(), b.code);
  } catch (const std::exception &e) {
    std::printf("exception %s\n", e.what());
  } catch (...) {
    std::printf("unknown, uncaught=%d\n", std::uncaught_exceptions());
  }
}

static int rethrow_twice() {
  try {
    try {
      throw Derived(3);
    } catch (Base &b) {
      b.code += 10;
      throw;
    }
  } catch (const Derived &d) {
    return d.code;
  }
  return -1;
}

static std::exception_ptr saved;

static void save() {
  try {
    throw std::logic_error("saved");
  } catch (...) {
    saved = std::current_exception();
  }
}

struct Throwing {
  std::unique_ptr<Tracer> member;
  explicit Throwing(bool fail) : member(new Tracer("member")) {
    if (fail) throw std::invalid_argument("constructor");
  }
};

int main() {
  for (int kind = 0; kind <= 5; kind++) classify(kind);
  std::printf("rethrow: %d\n", rethrow_twice());
  save();
  try {
    std::rethrow_exception(saved);
  } catch (const std::logic_error &e) {
    std::printf("rethrown %s\n", e.what());
  }
  try {
    Throwing t(true);
  } catch (const std::invalid_argument &e) {
    std::printf("caught %s\n", e.what());
  }
  int sum = 0;
  for (int i = 0; i < 1000; i++) {
    try {
      if (i % 3 == 0) throw i;
      sum += i;
    } catch (int v) {
      sum -= v;
    }
  }
  std::printf("loop: %d\n", sum);
  try {
    std::vector<int> v;
    v.at(3);
  } catch (const std::out_of_range &) {
    std::printf("out_of_range\n");
  }
  return 0;
}
