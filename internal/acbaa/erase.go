package acbaa

import (
	"fmt"
	"strconv"
)

// Erase removes everything Animal Crossing's web API keeps for an erased account, whose
// ACNH user id is the BAAS user id read as hex, the PID, or the earlier ids the
// uid-migration moved (all passed in uids): profile, web resources, names, the island
// profile it owns, uid moves from or to it, its best-friend list and requests, its
// entry in other players' best-friend lists, message cards, dream lands and history,
// Happy Home Network planner profile/follows/resorts, user icon, and owned blobs.
// Durable before returning.
func (s *Service) Erase(uids []uint64) (int, error) {
	gone := map[uint64]bool{}
	for _, u := range uids {
		if u != 0 {
			gone[u] = true
		}
	}
	if len(gone) == 0 {
		return 0, nil
	}
	var dropBlobs []string
	var dropOwners []uint64
	gonePlanners := map[uint64]bool{}

	s.mu.Lock()
	rows := 0
	for u := range gone {
		dropOwners = append(dropOwners, u)
		if land, ok := s.acbaaUserLand[u]; ok {
			if _, ok := s.acbaaLandProfiles[land]; ok {
				delete(s.acbaaLandProfiles, land)
				rows++
			}
			delete(s.acbaaUserLand, u)
			rows++
		}
		if _, ok := s.acbaaProfiles[u]; ok {
			delete(s.acbaaProfiles, u)
			rows++
		}
		if _, ok := s.acbaaResources[u]; ok {
			delete(s.acbaaResources, u)
			rows++
		}
		if _, ok := s.acbaaNames[u]; ok {
			delete(s.acbaaNames, u)
			rows++
		}
		if _, ok := s.acbaaFriendList[u]; ok {
			delete(s.acbaaFriendList, u)
			rows++
		}
		if _, ok := s.acbaaDreamHistory[u]; ok {
			delete(s.acbaaDreamHistory, u)
			rows++
		}
		if _, ok := s.acbaaResortFollows[u]; ok {
			delete(s.acbaaResortFollows, u)
			rows++
		}
		if _, ok := s.acbaaUserIcons[u]; ok {
			delete(s.acbaaUserIcons, u)
			rows++
		}
	}
	for k, v := range s.acbaaUIDMap {
		if gone[k] || gone[v] {
			delete(s.acbaaUIDMap, k)
			rows++
		}
	}
	for id, req := range s.acbaaFriendReqs {
		if gone[req.From] || gone[req.To] {
			delete(s.acbaaFriendReqs, id)
			rows++
		}
	}
	for owner, list := range s.acbaaFriendList {
		kept := list[:0]
		for _, f := range list {
			if gone[f] {
				rows++
				continue
			}
			kept = append(kept, f)
		}
		s.acbaaFriendList[owner] = kept
	}
	for id, c := range s.acbaaMessageCards {
		if gone[c.From] || gone[c.To] {
			delete(s.acbaaMessageCards, id)
			dropBlobs = append(dropBlobs, "msg/"+strconv.FormatUint(id, 10))
			rows++
		}
	}
	for id, rw := range s.acbaaRewardItems {
		if gone[rw.To] {
			delete(s.acbaaRewardItems, id)
			rows++
		}
	}
	for id, d := range s.acbaaDreamLands {
		if gone[d.Owner] {
			delete(s.acbaaDreamLands, id)
			dropBlobs = append(dropBlobs, fmt.Sprintf("dream/%d/meta", id))
			for _, c := range d.Contents {
				if c.BlobRel != "" {
					dropBlobs = append(dropBlobs, "dream/"+c.BlobRel)
				}
			}
			rows++
		}
	}
	for tok, t := range s.acbaaUploadTickets {
		if gone[t.Owner] {
			delete(s.acbaaUploadTickets, tok)
			dropBlobs = append(dropBlobs, "dream/staging/"+tok)
			rows++
		}
	}
	for id, p := range s.acbaaResortPlanners {
		if gone[p.Owner] {
			gonePlanners[id] = true
			delete(s.acbaaResortPlanners, id)
			rows++
		}
	}
	for owner, list := range s.acbaaResortFollows {
		kept := list[:0]
		for _, pid := range list {
			if gonePlanners[pid] {
				rows++
				continue
			}
			kept = append(kept, pid)
		}
		s.acbaaResortFollows[owner] = kept
	}
	for id, res := range s.acbaaResorts {
		if gone[res.Owner] || gonePlanners[res.PlannerID] {
			delete(s.acbaaResorts, id)
			prefix := fmt.Sprintf("resort/%d/", id)
			for _, part := range []string{"body", "meta", "image1", "image2", "web_image1", "web_image2"} {
				dropBlobs = append(dropBlobs, prefix+part)
			}
			rows++
		}
	}
	goneDesignPlayers := map[uint64]bool{}
	for id, dp := range s.acbaaDesignPlayers {
		if gone[dp.Owner] {
			goneDesignPlayers[id] = true
			delete(s.acbaaDesignPlayers, id)
			rows++
		}
	}
	for id, d := range s.acbaaDesigns {
		if gone[d.Owner] || goneDesignPlayers[d.DesignPlayerID] {
			delete(s.acbaaDesigns, id)
			prefix := fmt.Sprintf("design/%d/", id)
			for _, part := range []string{"body", "meta", "net_image", "preview_image"} {
				dropBlobs = append(dropBlobs, prefix+part)
			}
			rows++
		}
	}
	err := s.acbaaSaveErrLocked()
	s.mu.Unlock()

	for _, rel := range dropBlobs {
		s.deleteBlob(rel)
	}
	for _, u := range dropOwners {
		s.deleteBlobsByOwner(u)
	}
	return rows, err
}
