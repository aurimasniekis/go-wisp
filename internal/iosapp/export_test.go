package iosapp

import "time"

// SetKeepVoiceLimit changes how long keeping a voice note may hold up its
// message. Call it before one is kept.
func SetKeepVoiceLimit(g *Gateway, d time.Duration) { g.keepVoiceLimit = d }

// HookDecode runs fn while a voice message is being decoded.
func HookDecode(g *Gateway, fn func()) { g.onDecode = fn }
