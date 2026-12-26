package main

import "testing"

func TestShort(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0", 9999: "9999", -9999: "-9999", 10_000: "10K", 12_345: "12.3K", 999_499: "999K",
		999_500: "1M", 1_234_567: "1.23M", 999_950_000: "1G", 7_800_000_000: "7.8G",
		999_900_000_000: "1T", -1_500_000: "-1.5M",
	} {
		if got := short(n); got != want {
			t.Errorf("short(%d) = %q, want %q", n, got, want)
		}
	}
}
