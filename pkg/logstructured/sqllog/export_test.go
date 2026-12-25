package sqllog

func (s *SQLLog) CompactTo(from, to int64) (int64, error) {
	rev, _, err := s.compact(from, to)
	return rev, err
}

var QueryErrRows = queryErrRows
