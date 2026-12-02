package handler

import (
	"net/http"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/fsck"
	"github.com/ddy2006/packfs/internal/fsops"
)

func (s *Server) listMounts(w http.ResponseWriter, r *http.Request) {
	mounts, err := fsops.ListMounts()
	if err != nil {
		writeOpError(w, err)
		return
	}
	writeOK(w, mounts)
}

type fsckRequest struct {
	DatasetUID string `json:"dataset_uid"`
	ArcsetID   int64  `json:"arcset_id"`
	Checksum   bool   `json:"checksum"`
	EC         bool   `json:"ec"`
}

func (s *Server) fsck(w http.ResponseWriter, r *http.Request) {
	var req fsckRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if (req.DatasetUID == "") == (req.ArcsetID == 0) {
		writeError(w, http.StatusBadRequest, "exactly one of dataset_uid or arcset_id is required")
		return
	}
	opts := fsck.Options{Checksum: req.Checksum, EC: req.EC}
	var report *fsck.Report
	var err error
	if req.DatasetUID != "" {
		if err := dataset.ValidateUID(req.DatasetUID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		report, err = fsck.CheckDataset(r.Context(), dataset.DBPath(s.DBDir, req.DatasetUID), opts)
	} else {
		if !s.requirePG(w) {
			return
		}
		report, err = fsck.CheckArcset(r.Context(), s.Pool, req.ArcsetID, opts)
	}
	if err != nil {
		writeOpError(w, err)
		return
	}
	writeOK(w, report)
}
