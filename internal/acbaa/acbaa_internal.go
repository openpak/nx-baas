package acbaa

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// CatalogSnapshot is the read-only export exposed to internal companion
// services (such as OpenCrossing) over /internal/acbaa/catalog.
type CatalogSnapshot struct {
	Designs []CatalogDesign `json:"designs"`
	Dreams  []CatalogDream  `json:"dreams"`
	Resorts []CatalogResort `json:"resorts"`
}

// CatalogDesign is a published Custom Design in the internal catalog export.
type CatalogDesign struct {
	ID               uint64 `json:"id"`
	DesignPlayerID   uint64 `json:"design_player_id"`
	DesignPlayerName string `json:"design_player_name"`
	Owner            uint64 `json:"owner"`
	LandName         string `json:"land_name,omitempty"`
	Title            string `json:"title,omitempty"`
	Pro              bool   `json:"pro"`
	DesignType       string `json:"design_type,omitempty"`
	Lang             string `json:"lang,omitempty"`
	OfficialFlag     bool   `json:"official_flag"`
	Digest           string `json:"digest"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
	DownloadCount    uint64 `json:"download_count"`
	ImageBlob        string `json:"image_blob,omitempty"`
	MetaBlob         string `json:"meta_blob"`
}

// CatalogDream is a published Dream Island in the internal catalog export.
type CatalogDream struct {
	ID           uint64 `json:"id"`
	Owner        uint64 `json:"owner"`
	LandName     string `json:"land_name"`
	OwnerName    string `json:"owner_name,omitempty"`
	Lang         string `json:"lang,omitempty"`
	OfficialFlag bool   `json:"official_flag"`
	Digest       string `json:"digest"`
	CreatedAt    int64  `json:"created_at"`
	ContentID    uint64 `json:"content_id"`
}

// CatalogResort is a published Happy Home Network home/facility in the
// internal catalog export.
type CatalogResort struct {
	ID            uint64 `json:"id"`
	PlannerID     uint64 `json:"planner_id"`
	PlannerName   string `json:"planner_name"`
	PlannerGrade  uint64 `json:"planner_grade"`
	Owner         uint64 `json:"owner"`
	StructureKind uint64 `json:"structure_kind"`
	VisitCount    uint64 `json:"visit_count"`
	Lang          string `json:"lang,omitempty"`
	OfficialFlag  bool   `json:"official_flag"`
	Digest        string `json:"digest"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
	ImageBlob     string `json:"image_blob"`
	Image2Blob    string `json:"image2_blob,omitempty"`
}

// Catalog returns a consistent, deterministically sorted snapshot of all
// publicly listed designs, dream islands, and Happy Home Network resorts.
func (s *Service) Catalog() CatalogSnapshot {
	snap := CatalogSnapshot{
		Designs: []CatalogDesign{},
		Dreams:  []CatalogDream{},
		Resorts: []CatalogResort{},
	}
	s.mu.Lock()
	for _, d := range s.acbaaDesigns {
		if d.ID == 0 || d.Digest == "" {
			continue
		}
		pName := s.acbaaDesignPlayers[d.DesignPlayerID].Name
		if pName == "" {
			pName = d.DesignPlayerName
		}
		if pName == "" {
			pName = s.acbaaNames[d.Owner].User
		}
		landName := d.LandName
		if landName == "" {
			landName = s.acbaaNames[d.Owner].Land
		}
		var imgBlob string
		if d.HasNetImage {
			imgBlob = fmt.Sprintf("design/%d/net_image", d.ID)
		} else if d.HasPreviewImage {
			imgBlob = fmt.Sprintf("design/%d/preview_image", d.ID)
		}
		snap.Designs = append(snap.Designs, CatalogDesign{
			ID:               d.ID,
			DesignPlayerID:   d.DesignPlayerID,
			DesignPlayerName: pName,
			Owner:            d.Owner,
			LandName:         landName,
			Title:            d.Title,
			Pro:              d.Pro,
			DesignType:       d.DesignType,
			Lang:             d.Lang,
			OfficialFlag:     d.Owner == DefaultOfficialSwitchUID,
			Digest:           d.Digest,
			CreatedAt:        d.CreatedAt,
			UpdatedAt:        d.UpdatedAt,
			DownloadCount:    d.DownloadCount,
			ImageBlob:        imgBlob,
			MetaBlob:         fmt.Sprintf("design/%d/meta", d.ID),
		})
	}
	for _, d := range s.acbaaDreamLands {
		if d.ID == 0 || d.ContentID == 0 || len(d.Contents) == 0 || len(d.Digest) != 40 {
			continue
		}
		landName := d.LandName
		if landName == "" {
			landName = s.acbaaNames[d.Owner].Land
		}
		snap.Dreams = append(snap.Dreams, CatalogDream{
			ID:           d.ID,
			Owner:        d.Owner,
			LandName:     landName,
			OwnerName:    s.acbaaNames[d.Owner].User,
			Lang:         d.Lang,
			OfficialFlag: d.OfficialFlag || d.Owner == DefaultOfficialSwitchUID,
			Digest:       d.Digest,
			CreatedAt:    d.CreatedAt,
			ContentID:    d.ContentID,
		})
	}
	for _, r := range s.acbaaResorts {
		if r.ID == 0 || len(r.Digest) != 40 {
			continue
		}
		p := hydratePlanner(s.acbaaResortPlanners[r.PlannerID])
		pName := p.Name
		if pName == "" {
			pName = s.acbaaNames[r.Owner].User
		}
		cr := CatalogResort{
			ID:            r.ID,
			PlannerID:     r.PlannerID,
			PlannerName:   pName,
			PlannerGrade:  p.Grade,
			Owner:         r.Owner,
			StructureKind: r.StructureKind,
			VisitCount:    r.VisitCount,
			Lang:          r.Lang,
			OfficialFlag:  r.Owner == DefaultOfficialSwitchUID,
			Digest:        r.Digest,
			CreatedAt:     r.CreatedAt,
			UpdatedAt:     r.UpdatedAt,
			ImageBlob:     fmt.Sprintf("resort/%d/web_image1", r.ID),
		}
		if r.HasWebImage2 {
			cr.Image2Blob = fmt.Sprintf("resort/%d/web_image2", r.ID)
		} else if r.HasImage2 {
			cr.Image2Blob = fmt.Sprintf("resort/%d/image2", r.ID)
		}
		snap.Resorts = append(snap.Resorts, cr)
	}
	s.mu.Unlock()

	sort.Slice(snap.Designs, func(i, j int) bool { return snap.Designs[i].ID < snap.Designs[j].ID })
	sort.Slice(snap.Dreams, func(i, j int) bool { return snap.Dreams[i].ID < snap.Dreams[j].ID })
	sort.Slice(snap.Resorts, func(i, j int) bool { return snap.Resorts[i].ID < snap.Resorts[j].ID })
	return snap
}

// ReadPublicBlob reads a safe, allowlisted public media/meta blob for internal
// catalog consumers (design/{id}/{net_image,preview_image,meta} or
// resort/{id}/{web_image1,web_image2,image1,image2}).
func (s *Service) ReadPublicBlob(rel string) ([]byte, bool, error) {
	if rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, "\\") {
		return nil, false, nil
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+rel), "/")
	parts := strings.Split(cleaned, "/")
	if len(parts) != 3 {
		return nil, false, nil
	}
	switch parts[0] {
	case "design":
		switch parts[2] {
		case "net_image", "preview_image", "meta":
		default:
			return nil, false, nil
		}
	case "resort":
		switch parts[2] {
		case "web_image1", "web_image2", "image1", "image2":
		default:
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	return s.getBlob(cleaned)
}
