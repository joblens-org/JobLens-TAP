package jobs

type AuthorizedTagWindow struct {
	ClusterRef string
	From       string
	To         string
}

func (s *AuthorizedJobScope) TagWindows(from, to string) ([]AuthorizedTagWindow, error) {
	for _, value := range []string{from, to} {
		if value != "" {
			if _, err := parseJobTime(value); err != nil {
				return nil, ErrInvalidJobWindow
			}
		}
	}
	windows := make([]AuthorizedTagWindow, 0, len(s.tags))
	refs := s.ClusterRefs()
	for i, tag := range s.tags {
		single := &AuthorizedJobScope{bounds: map[string]JobTimeBounds{tag: s.bounds[tag]}}
		lower, upper, err := single.ClampWindow(from, to)
		if err != nil {
			continue
		}
		windows = append(windows, AuthorizedTagWindow{ClusterRef: refs[i], From: lower, To: upper})
	}
	if len(windows) == 0 {
		return nil, ErrInvalidJobWindow
	}
	return windows, nil
}
