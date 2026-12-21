package store

// MetricRow is one host's averages over a bucket of res seconds starting at T (Unix ms).
type MetricRow struct {
	HostID             int64
	T                  int64
	CPU, IOWait, Steal float64
	MemUsed, MemTotal  uint64
	Load1, RX, TX      float64
	DiskR, DiskW       float64
}

const metricCols = "t, cpu, iowait, steal, mem_used, mem_total, load1, rx, tx, disk_r, disk_w"

// AddMetrics stores rows at resolution res, replacing a bucket written before. Rows of a host deleted meanwhile are
// dropped.
func (s *Store) AddMetrics(res int, rows []MetricRow) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rows {
		_, err := tx.Exec("INSERT OR REPLACE INTO metrics (host_id, res, "+metricCols+") SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? "+
			"WHERE EXISTS (SELECT 1 FROM hosts WHERE id = ?)",
			r.HostID, res, r.T, r.CPU, r.IOWait, r.Steal, r.MemUsed, r.MemTotal, r.Load1, r.RX, r.TX, r.DiskR, r.DiskW, r.HostID)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RollupMetrics fills missing buckets at resolution to from finer rows in the aligned range [start, end).
// Never replace an existing average: some of its source rows may already have expired.
func (s *Store) RollupMetrics(from, to int, start, end int64) error {
	_, err := s.db.Exec("INSERT INTO metrics (host_id, res, "+metricCols+") "+
		"SELECT host_id, ?, t - t % ? AS bucket, avg(cpu), avg(iowait), avg(steal), CAST(avg(mem_used) AS INTEGER), "+
		"max(mem_total), avg(load1), avg(rx), avg(tx), avg(disk_r), avg(disk_w) FROM metrics "+
		"WHERE res = ? AND t >= ? AND t < ? GROUP BY host_id, bucket ON CONFLICT (host_id, res, t) DO NOTHING",
		to, int64(to)*1000, from, start, end)
	return err
}

// PruneMetrics drops rows at resolution res older than before (Unix ms).
func (s *Store) PruneMetrics(res int, before int64) error {
	_, err := s.db.Exec("DELETE FROM metrics WHERE res = ? AND t < ?", res, before)
	return err
}

// Metrics returns a host's rows at resolution res from since (Unix ms) on, oldest first.
func (s *Store) Metrics(hostID int64, res int, since int64) ([]MetricRow, error) {
	rows, err := s.db.Query("SELECT "+metricCols+" FROM metrics WHERE host_id = ? AND res = ? AND t >= ? ORDER BY t", hostID, res, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MetricRow
	for rows.Next() {
		r := MetricRow{HostID: hostID}
		if err := rows.Scan(&r.T, &r.CPU, &r.IOWait, &r.Steal, &r.MemUsed, &r.MemTotal, &r.Load1, &r.RX, &r.TX, &r.DiskR, &r.DiskW); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
