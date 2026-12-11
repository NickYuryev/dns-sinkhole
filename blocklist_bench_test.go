package main

import (
	"fmt"
	"strings"
	"testing"
)

func benchList(b *testing.B) *List {
	var sb strings.Builder
	for i := 0; i < 250_000; i++ {
		fmt.Fprintf(&sb, "bench-%d.example.com\n", i)
	}
	l, err := ParseList(strings.NewReader(sb.String()))
	if err != nil {
		b.Fatal(err)
	}
	return l
}

func BenchmarkContainsHitSubdomain(b *testing.B) {
	l := benchList(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !l.Contains("a.b.bench-54321.example.com") {
			b.Fatal("expected hit")
		}
	}
}

func BenchmarkContainsMiss(b *testing.B) {
	l := benchList(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if l.Contains("www.not-in-list.example.net") {
			b.Fatal("expected miss")
		}
	}
}
