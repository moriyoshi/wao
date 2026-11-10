// tz prints how the local time functions behave in the configured time zone.
#include <stdio.h>
#include <string.h>
#include <time.h>

static void show(const char *label, const struct tm *t) {
  printf("%s: %04d-%02d-%02d %02d:%02d:%02d wday=%d yday=%d isdst=%d gmtoff=%ld\n", label, t->tm_year + 1900,
         t->tm_mon + 1, t->tm_mday, t->tm_hour, t->tm_min, t->tm_sec, t->tm_wday, t->tm_yday, t->tm_isdst, (long)t->tm_gmtoff);
}

int main(void) {
  tzset();
  printf("tzname=%s,%s timezone=%ld daylight=%d\n", tzname[0], tzname[1], (long)timezone, daylight);
  // January and July, an instant inside each spring and autumn transition, and
  // times before the epoch.
  time_t instants[] = {1704067200, 1720000000, 1710054000, 1710057600, 1730613600, 1730617200, -86400, 0};
  for (size_t i = 0; i < sizeof instants / sizeof instants[0]; i++) {
    struct tm local;
    localtime_r(&instants[i], &local);
    char label[32];
    snprintf(label, sizeof label, "local %lld", (long long)instants[i]);
    show(label, &local);
    char text[64];
    strftime(text, sizeof text, "%c %Z %z", &local);
    printf("strftime: %s\n", text);
    struct tm copy = local;
    printf("mktime=%lld\n", (long long)mktime(&copy));
    show("normalized", &copy);
  }
  // Out-of-range fields normalize, and tm_isdst selects the side of a change.
  for (int isdst = -1; isdst <= 1; isdst++) {
    struct tm t;
    memset(&t, 0, sizeof t);
    t.tm_year = 124;
    t.tm_mon = 6;
    t.tm_mday = 45;
    t.tm_hour = 25;
    t.tm_min = 90;
    t.tm_isdst = isdst;
    time_t r = mktime(&t);
    printf("isdst input %d: %lld\n", isdst, (long long)r);
    show("result", &t);
  }
  return 0;
}
