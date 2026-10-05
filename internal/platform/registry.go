package platform

// Factory builds an Adapter. Registered in internal/bot's wiring (not here)
// to avoid this package importing every adapter package, which would make
// adding Discord/LINE later touch this file unnecessarily — bot.go does
// the switch on config.PlatformActive() instead.
type Factory func() Adapter
