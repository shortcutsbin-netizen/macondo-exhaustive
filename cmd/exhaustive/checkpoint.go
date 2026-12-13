package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const checkpointVersion = 5

type checkpointData struct {
	Version        int          `json:"version"`
	PosHash        string       `json:"pos_hash"`
	TotalTasks     int          `json:"total_tasks"`
	Frontier       int          `json:"frontier"`
	Agg            counters     `json:"agg"`
	RootTallies    []childStat  `json:"root_tallies"`
	Sample         []Divergence `json:"sample,omitempty"`
	WpBytes        int64        `json:"wp_bytes"`
	DsBytes        int64        `json:"ds_bytes"`
	DvBytes        int64        `json:"dv_bytes"`
	WpListed       int64        `json:"wp_listed"`
	DsListed       int64        `json:"ds_listed"`
	DvListed       int64        `json:"dv_listed"`
	WpMarked       bool         `json:"wp_marked"`
	DsMarked       bool         `json:"ds_marked"`
	DvMarked       bool         `json:"dv_marked"`
	ElapsedSeconds float64      `json:"elapsed_seconds"`
	MaxDepth       int64        `json:"max_depth"`
}

// writeCheckpoint atomically persists the merged frontier so a resumed run can skip every fully merged root move
func (co *coordinator) writeCheckpoint() error {
	if co.opts.CheckpointFile == "" {
		return nil
	}
	var sizes [3]int64
	for i, bw := range []*blockWriter{co.wpFinal, co.dsFinal, co.dvFinal} {
		if err := bw.flush(); err != nil {
			return err
		}
		n, err := bw.size()
		if err != nil {
			return err
		}
		sizes[i] = n
	}
	cd := checkpointData{
		Version:        checkpointVersion,
		PosHash:        co.posHash,
		TotalTasks:     co.split.taskCount,
		Frontier:       co.frontier,
		Agg:            co.agg,
		RootTallies:    co.rootTallies[:co.frontier],
		Sample:         co.sample,
		WpBytes:        sizes[0],
		DsBytes:        sizes[1],
		DvBytes:        sizes[2],
		WpListed:       co.wpListed.Load(),
		DsListed:       co.dsListed.Load(),
		DvListed:       co.dvListed.Load(),
		WpMarked:       co.wpMarked,
		DsMarked:       co.dsMarked,
		DvMarked:       co.dvMarked,
		ElapsedSeconds: co.elapsed().Seconds(),
		MaxDepth:       co.displayDepth.Load(),
	}
	data, err := json.Marshal(&cd)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(co.opts.CheckpointFile), 0o755); err != nil {
		return err
	}
	tmp := co.opts.CheckpointFile + ".tmp"
	tf, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := tf.Write(data); err != nil {
		tf.Close()
		return err
	}
	if err := tf.Sync(); err != nil {
		tf.Close()
		return err
	}
	if err := tf.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, co.opts.CheckpointFile)
}

// loadCheckpoint restores the merged frontier state so unfinished root moves can be redistributed to workers
func (co *coordinator) loadCheckpoint() error {
	data, err := os.ReadFile(co.opts.CheckpointFile)
	if err != nil {
		return fmt.Errorf("reading checkpoint: %w", err)
	}
	var cd checkpointData
	if err := json.Unmarshal(data, &cd); err != nil {
		return fmt.Errorf("parsing checkpoint: %w", err)
	}
	if cd.Version != checkpointVersion {
		return fmt.Errorf("checkpoint version %d unsupported (want %d); checkpoints from other builds cannot be resumed", cd.Version, checkpointVersion)
	}
	if cd.PosHash != co.posHash {
		return fmt.Errorf("checkpoint position hash mismatch: the checkpoint was created from a different position, lexicon, or letter distribution setting")
	}
	if cd.TotalTasks != co.split.taskCount {
		return fmt.Errorf("checkpoint task count %d does not match this position's %d first moves; the checkpoint was created with different inputs", cd.TotalTasks, co.split.taskCount)
	}
	if cd.Frontier < 0 || cd.Frontier > cd.TotalTasks || len(cd.RootTallies) != cd.Frontier {
		return fmt.Errorf("checkpoint is internally inconsistent; delete it and rerun without -resume")
	}
	co.frontier = cd.Frontier
	co.agg = cd.Agg
	co.resumeBase = cd.Agg
	copy(co.rootTallies, cd.RootTallies)
	co.sample = cd.Sample
	co.wpListed.Store(cd.WpListed)
	co.dsListed.Store(cd.DsListed)
	co.dvListed.Store(cd.DvListed)
	co.wpMarked = cd.WpMarked
	co.dsMarked = cd.DsMarked
	co.dvMarked = cd.DvMarked
	co.elapsedPrior = timeDurationFromSeconds(cd.ElapsedSeconds)
	co.displayDepth.Store(cd.MaxDepth)
	co.wpBytesSaved = cd.WpBytes
	co.dsBytesSaved = cd.DsBytes
	co.dvBytesSaved = cd.DvBytes
	return nil
}