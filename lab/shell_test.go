package main

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func labSeq(token string, args ...string) string {
	raw := strings.Join(args, "\x00") + "\x00"
	return labSeqStart + token + ";" + base64.StdEncoding.EncodeToString([]byte(raw)) + "\a"
}

// The lab's sequences are taken out of the shell's output however the
// output is cut into writes, and everything else passes through untouched.
func TestSeqFilter(t *testing.T) {
	stream := "one\x1b[1mtwo\x1b" + labSeq("tok", "ask", "why not", "") +
		"three" + labSeq("other", "submit") + "\x1b]0;title\a" + labSeq("tok", "check") + "four\x1b]53"
	want := "one\x1b[1mtwo\x1bthree\x1b]0;title\afour\x1b]53"
	for chunk := 1; chunk <= len(stream); chunk++ {
		var out bytes.Buffer
		var got [][]string
		f := &seqFilter{out: &out, token: "tok", handle: func(a []string) bool {
			got = append(got, a)
			return false
		}}
		for i := 0; i < len(stream); i += chunk {
			f.Write([]byte(stream[i:min(i+chunk, len(stream))]))
		}
		f.flush()
		if out.String() != want {
			t.Fatalf("chunk %d: output %q, want %q", chunk, out.String(), want)
		}
		if len(got) != 2 || strings.Join(got[0], "|") != "ask|why not|" || strings.Join(got[1], "|") != "check" {
			t.Fatalf("chunk %d: commands %q", chunk, got)
		}
	}
}

// Once a command ends the shell, nothing more reaches the screen.
func TestSeqFilterStop(t *testing.T) {
	var out bytes.Buffer
	f := &seqFilter{out: &out, token: "tok", handle: func([]string) bool { return true }}
	f.Write([]byte("before" + labSeq("tok", "submit") + "after"))
	f.Write([]byte("more"))
	f.flush()
	if out.String() != "before" {
		t.Fatalf("output %q", out.String())
	}
}

func TestSplitBatch(t *testing.T) {
	got := splitBatch("one\ntwo\n\nm 0\n\nm 1\nlate\n\nm 124\ncut off", "m")
	want := []scriptResult{{"one\ntwo", 0}, {"", 1}, {"late", 124}}
	if len(got) != len(want) {
		t.Fatalf("%q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %q, want %q", i, got[i], want[i])
		}
	}
}

// Several pasted lines are several commands, each read by a prompt of its own.
func TestKeyboardOneLine(t *testing.T) {
	k := &keyboard{pending: []byte("check\rwhy\rhi")}
	for _, want := range []string{"check\r", "why\r", "hi"} {
		buf := make([]byte, 100)
		n, _ := k.Read(buf)
		if got := string(buf[:n]); got != want {
			t.Errorf("read %q, want %q", got, want)
		}
	}
}
