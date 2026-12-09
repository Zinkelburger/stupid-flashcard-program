package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"

	"golang.org/x/term"
)

const detachKey = 0x1d // Ctrl-]

// console attaches the terminal to the VM's serial console: the boot menu,
// emergency shells and login prompt, like the console window on the exam.
func console(n Node) error {
	if !isRunning(n) {
		return fmt.Errorf("%s is not running", n.Name)
	}
	conn, err := net.Dial("unix", serialPath(n))
	if err != nil {
		return fmt.Errorf("cannot open the console of %s: %v", n.Name, err)
	}
	defer conn.Close()

	fmt.Printf("%s\n", dim("── console of "+n.Name+" ── Ctrl-] detaches ── press Enter if the screen looks empty ──"))
	if tail := consoleTail(n, 12); tail != "" {
		fmt.Println(tail)
	}
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		old, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer func() {
			term.Restore(fd, old)
			fmt.Printf("\n%s\n", dim("── detached from "+n.Name+" ──"))
		}()
	}
	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	go func() {
		io.Copy(os.Stdout, conn)
		finish()
	}()
	go func() {
		buf := make([]byte, 256)
		for {
			k, err := os.Stdin.Read(buf)
			if err != nil {
				finish()
				return
			}
			for i := 0; i < k; i++ {
				if buf[i] == detachKey {
					conn.Write(buf[:i])
					finish()
					return
				}
			}
			if _, err := conn.Write(buf[:k]); err != nil {
				return
			}
		}
	}()
	<-done
	return nil
}

// consoleTail returns the last lines the guest printed on its console.
func consoleTail(n Node, lines int) string {
	b, err := os.ReadFile(consoleLog(n))
	if err != nil || len(b) == 0 {
		return ""
	}
	if len(b) > 8192 {
		b = b[len(b)-8192:]
	}
	all := strings.Split(strings.ReplaceAll(strings.TrimRight(string(b), "\r\n"), "\r", ""), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}
