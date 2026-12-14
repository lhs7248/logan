package workbench

import (
	"encoding/json"
	"maps"
)

type usage struct{ total, project int64 }

func (u *usage) add(owner, project string, n int64) {
	u.total += n
	if owner == project {
		u.project += n
	}
}

func (s *Server) limits(project string) (raw, events int64) {
	raw, events = s.cfg.MaxRawBytes, s.cfg.MaxEventBytes
	for _, p := range s.cfg.Projects {
		if p.ID != project {
			continue
		}
		if p.MaxRawBytes > 0 {
			raw = min(raw, p.MaxRawBytes)
		}
		if p.MaxEventBytes > 0 {
			events = min(events, p.MaxEventBytes)
		}
		break
	}
	return
}

func (s *Server) rawFull(project string, n int64) bool {
	limit, _ := s.limits(project)
	u := s.state.rawUsage(project)
	return n > limit-u.project || n > s.cfg.MaxRawBytes-u.total
}

func eventSize(ev Record) int64 {
	b, _ := json.Marshal(ev)
	return int64(len(b) + len(str(ev["id"])) + 4)
}

func (s *State) eventUsage(project string) usage {
	var u usage
	if s.cold != nil {
		u = usage{s.cold.eventBytes, s.cold.byProject[project]}
	}
	for _, ev := range s.Objects["events"] {
		u.add(str(ev["projectId"]), project, eventSize(ev))
	}
	return u
}

func (s *Server) eventsFull(project string, n int64) bool {
	_, limit := s.limits(project)
	u := s.state.eventUsage(project)
	return n > limit-u.project || n > s.cfg.MaxEventBytes-u.total || (s.cfg.MaxStateBytes > 0 && n > s.cfg.MaxStateBytes-u.total)
}

func (s *Server) overCapacity() bool {
	if s.cfg.MaxStateBytes > 0 && s.state.exceeds(s.cfg.MaxStateBytes) {
		return true
	}
	if p := s.state.pending; p != nil && s.eventsFull(p.project, p.size) {
		return true
	}
	meta := *s.state
	meta.Objects = maps.Clone(meta.Objects)
	delete(meta.Objects, "events")
	delete(meta.Objects, "raw")
	return meta.exceeds(s.cfg.MaxMetadataBytes)
}
