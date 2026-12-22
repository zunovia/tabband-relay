//go:build !windows

package main

// windowNotices: outside Windows the text is already on standard error.
var windowNotices = notices{}
