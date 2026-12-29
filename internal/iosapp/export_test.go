package iosapp

import "time"

// SetKeepVoiceLimit changes how long keeping a voice note may hold up its
// message. Call it before one is kept.
func SetKeepVoiceLimit(g *Gateway, d time.Duration) { g.keepVoiceLimit = d }

// HookKeepWait runs fn before KeepVoice waits for the file it keeps. Call it
// before one is kept.
func HookKeepWait(g *Gateway, fn func(ready func() bool)) { g.onKeepWait = fn }

// HookDecode runs fn while a voice message is being decoded.
func HookDecode(g *Gateway, fn func()) { g.onDecode = fn }
