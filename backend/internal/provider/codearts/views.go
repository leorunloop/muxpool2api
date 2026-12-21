package codearts

// RealmStats 给 /health 汇聚用：总账号数与可用账号数。
func (s *Service) RealmStats() (int, int) {
	stats := s.Stats()
	return stats["total"], stats["healthy"]
}
