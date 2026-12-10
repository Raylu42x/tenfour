package mesh

// SO_REUSEPORT is 15 on every Linux architecture; Go's syscall package
// doesn't export it for some (e.g. 32-bit ARM Raspberry Pi).
const soReusePort = 0xf
