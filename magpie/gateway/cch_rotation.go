package gateway

import "strings"

// CCHCredentialChanged runs on the live server after the new file is visible.
func (s *Server) CCHCredentialChanged(id string, moved bool) {
	if moved {
		s.mu.Lock()
		for k := range s.unfit {
			if strings.HasPrefix(k, id+"\x00") {
				delete(s.unfit, k)
				delete(s.unfitUntil, k)
			}
		}
		s.mu.Unlock()
	}
	s.UnrestAll(id)
}
