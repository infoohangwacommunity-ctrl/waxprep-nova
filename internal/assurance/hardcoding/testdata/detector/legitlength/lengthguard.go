// Negative control: byte limits on protocol buffers, not student content.
package legitlength

func FrameTooLarge(frame []byte) bool {
	return len(frame) > 4096
}

func TrailerSize(header map[string]string) int {
	return len(header)
}
