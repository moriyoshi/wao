// Everything here is emitted into a COMDAT group by each object that uses it.
inline int shared_counter() {
  static int n = 0;
  return ++n;
}
template <class T> struct Box {
  static int count;
};
template <class T> int Box<T>::count = 100;
