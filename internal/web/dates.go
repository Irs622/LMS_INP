package web

import (
	"fmt"
	"time"
)

var shortMonthsID = [...]string{"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}

// DateID formats t in local time as "21 Des 2026". time.Format only knows
// English month names, so screens use this instead of a "Jan" layout.
func DateID(t time.Time) string {
	t = t.Local()
	return fmt.Sprintf("%02d %s %d", t.Day(), shortMonthsID[t.Month()-1], t.Year())
}

// DateTimeID formats t in local time as "21 Des 2026 09:00".
func DateTimeID(t time.Time) string {
	return DateID(t) + " " + t.Local().Format("15:04")
}
