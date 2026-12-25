package main

import (
	"context"
	"fmt"
	"log"
	"os"
	goruntime "runtime"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

// startNotifier returns a function that shows Windows notifications.
//
// All notification calls run on one thread of their own. Windows ties COM to
// threads: OnStartup runs on a thread without COM, so registering there fails
// (0x800401F0), and OnBeforeClose runs on the window's thread, where the toast
// library's own setup is refused (0x80010106).
//
// The program has no console, so problems are written to logFile.
func startNotifier(ctx context.Context, logFile string, clicked func()) func(title, text string) {
	type message struct{ title, text string }
	queue := make(chan message, 16)

	go func() {
		goruntime.LockOSThread() // never unlocked: this thread belongs to notifications

		l := log.New(os.Stderr, "", log.LstdFlags)
		if f, err := os.Create(logFile); err == nil {
			l.SetOutput(f)
		}
		if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil {
			l.Printf("COM: %v", err)
		}
		ready := false
		if err := runtime.InitializeNotifications(ctx); err != nil {
			l.Printf("setup failed: %v", err)
		} else {
			ready = true
			runtime.OnNotificationResponse(ctx, func(runtime.NotificationResult) { clicked() })
			l.Print("ready")
		}

		n := 0
		for m := range queue {
			if !ready {
				l.Printf("not shown, setup failed earlier: %s", m.title)
				continue
			}
			n++
			o := runtime.NotificationOptions{ID: fmt.Sprintf("steamlookup-%d-%d", os.Getpid(), n), Title: m.title, Body: m.text}
			err := runtime.SendNotification(ctx, o)
			if err != nil {
				// The library reports "already initialised" as an error on its
				// first use, and works from the second call on.
				time.Sleep(50 * time.Millisecond)
				err = runtime.SendNotification(ctx, o)
			}
			if err != nil {
				l.Printf("not shown: %s: %v", m.title, err)
			} else {
				l.Printf("sent: %s", m.title)
			}
		}
	}()

	return func(title, text string) {
		select {
		case queue <- message{title, text}:
		default: // never block the window
		}
	}
}