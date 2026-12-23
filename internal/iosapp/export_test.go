package iosapp

// HookDecode runs fn while a voice message is being decoded.
func HookDecode(g *Gateway, fn func()) { g.onDecode = fn }
