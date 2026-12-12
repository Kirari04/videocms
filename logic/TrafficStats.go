package logic

import (
	"ch/kirari04/videocms/models"
	"math"
	"time"
)

type TrafficStatPoint struct {
	Timestamp int64
	Bytes     uint64
}

type TrafficStatsData struct {
	Traffic         []TrafficStatPoint `json:"Traffic"`
	PlayerTraffic   []TrafficStatPoint `json:"PlayerTraffic,omitempty"`
	DownloadTraffic []TrafficStatPoint `json:"DownloadTraffic,omitempty"`
}

type aggregatedTrafficResult struct {
	Ts     int64   `gorm:"column:ts"`
	Source string  `gorm:"column:source"`
	Bytes  float64 `gorm:"column:bytes"`
}

func (s *Service) GetTrafficStats(from time.Time, to time.Time, points int, userID uint, fileID uint, qualityID uint) (TrafficStatsData, error) {
	result := TrafficStatsData{
		Traffic:         make([]TrafficStatPoint, 0),
		PlayerTraffic:   make([]TrafficStatPoint, 0),
		DownloadTraffic: make([]TrafficStatPoint, 0),
	}

	duration := to.Sub(from)
	points = min(points, 500)
	if duration <= 0 || duration > 100*366*24*time.Hour || points <= 0 {
		return result, nil
	}

	// Calculate step in seconds
	stepSeconds := int64(math.Ceil(duration.Seconds() / float64(points)))
	if stepSeconds < 1 {
		stepSeconds = 1
	}

	var aggregations []aggregatedTrafficResult

	query := s.Deps.DB.Model(&models.TrafficLog{}).
		Select(`
			(bucket_start / ? ) * ? as ts,
			source,
			CAST(SUM(bytes) AS INTEGER) as bytes
		`, stepSeconds, stepSeconds).
		Where("bucket_start >= ? AND bucket_start <= ?", from.UTC().Truncate(time.Minute).Unix(), to.Unix())

	if userID != 0 {
		query = query.Where("user_id = ?", userID)
	}
	if fileID != 0 {
		query = query.Where("file_id = ?", fileID)
	}
	if qualityID != 0 {
		query = query.Where("quality_id = ?", qualityID)
	}

	if err := query.Group("ts, source").
		Order("ts asc, source asc").
		Scan(&aggregations).Error; err != nil {
		return result, err
	}

	totalMap := make(map[int64]uint64)
	playerMap := make(map[int64]uint64)
	downloadMap := make(map[int64]uint64)
	for _, agg := range aggregations {
		bytes := uint64(agg.Bytes)
		totalMap[agg.Ts] += bytes
		if agg.Source == models.TrafficSourceDownload {
			downloadMap[agg.Ts] += bytes
		} else {
			playerMap[agg.Ts] += bytes
		}
	}

	// Iterate through all buckets to fill gaps with zeros
	startTs := from.Unix()
	endTs := to.Unix()

	// Align startTs to the grid
	startTs = (startTs / stepSeconds) * stepSeconds

	for ts := startTs; ts <= endTs; ts += stepSeconds {
		pointTs := ts * 1000 // Convert to Milliseconds for ApexCharts

		result.Traffic = append(result.Traffic, TrafficStatPoint{pointTs, totalMap[ts]})
		result.PlayerTraffic = append(result.PlayerTraffic, TrafficStatPoint{pointTs, playerMap[ts]})
		result.DownloadTraffic = append(result.DownloadTraffic, TrafficStatPoint{pointTs, downloadMap[ts]})
	}

	return result, nil
}

func (s *Service) GetUploadStats(from time.Time, to time.Time, points int, userID uint) (TrafficStatsData, error) {
	result := TrafficStatsData{
		Traffic: make([]TrafficStatPoint, 0),
	}

	duration := to.Sub(from)
	points = min(points, 500)
	if duration <= 0 || duration > 100*366*24*time.Hour || points <= 0 {
		return result, nil
	}

	// Calculate step in seconds
	stepSeconds := int64(math.Ceil(duration.Seconds() / float64(points)))
	if stepSeconds < 1 {
		stepSeconds = 1
	}

	var aggregations []aggregatedTrafficResult

	// Use strftime('%s') for comparison to handle timezone offsets correctly in SQLite
	query := s.Deps.DB.Model(&models.UploadLog{}).
		Select(`
			(CAST(strftime('%s', created_at) AS INTEGER) / ? ) * ? as ts,
			CAST(SUM(bytes) AS INTEGER) as bytes
		`, stepSeconds, stepSeconds).
		Where("CAST(strftime('%s', created_at) AS INTEGER) >= ? AND CAST(strftime('%s', created_at) AS INTEGER) <= ?", from.Unix(), to.Unix())

	if userID != 0 {
		query = query.Where("user_id = ?", userID)
	}

	if err := query.Group("ts").
		Order("ts asc").
		Scan(&aggregations).Error; err != nil {
		return result, err
	}

	// Convert aggregations to map for O(1) lookup
	aggMap := make(map[int64]uint64)
	for _, agg := range aggregations {
		aggMap[agg.Ts] = uint64(agg.Bytes)
	}

	// Iterate through all buckets to fill gaps with zeros
	startTs := from.Unix()
	endTs := to.Unix()

	// Align startTs to the grid
	startTs = (startTs / stepSeconds) * stepSeconds

	for ts := startTs; ts <= endTs; ts += stepSeconds {
		pointTs := ts * 1000 // Convert to Milliseconds for ApexCharts

		if val, ok := aggMap[ts]; ok {
			result.Traffic = append(result.Traffic, TrafficStatPoint{pointTs, val})
		} else {
			result.Traffic = append(result.Traffic, TrafficStatPoint{pointTs, 0})
		}
	}

	return result, nil
}

type aggregatedEncodingResult struct {
	Ts      int64   `gorm:"column:ts"`
	Seconds float64 `gorm:"column:seconds"`
}

func (s *Service) GetEncodingStats(from time.Time, to time.Time, points int, userID uint) (TrafficStatsData, error) {
	result := TrafficStatsData{
		Traffic: make([]TrafficStatPoint, 0),
	}

	duration := to.Sub(from)
	points = min(points, 500)
	if duration <= 0 || duration > 100*366*24*time.Hour || points <= 0 {
		return result, nil
	}

	// Calculate step in seconds
	stepSeconds := int64(math.Ceil(duration.Seconds() / float64(points)))
	if stepSeconds < 1 {
		stepSeconds = 1
	}

	var aggregations []aggregatedEncodingResult

	query := s.Deps.DB.Model(&models.EncodingLog{}).
		Select(`
			(CAST(strftime('%s', created_at) AS INTEGER) / ? ) * ? as ts,
			SUM(seconds) as seconds
		`, stepSeconds, stepSeconds).
		Where("CAST(strftime('%s', created_at) AS INTEGER) >= ? AND CAST(strftime('%s', created_at) AS INTEGER) <= ?", from.Unix(), to.Unix())

	if userID != 0 {
		query = query.Where("user_id = ?", userID)
	}

	if err := query.Group("ts").
		Order("ts asc").
		Scan(&aggregations).Error; err != nil {
		return result, err
	}

	aggMap := make(map[int64]uint64)
	for _, agg := range aggregations {
		aggMap[agg.Ts] = uint64(agg.Seconds)
	}

	startTs := from.Unix()
	endTs := to.Unix()
	startTs = (startTs / stepSeconds) * stepSeconds

	for ts := startTs; ts <= endTs; ts += stepSeconds {
		pointTs := ts * 1000

		if val, ok := aggMap[ts]; ok {
			result.Traffic = append(result.Traffic, TrafficStatPoint{pointTs, val})
		} else {
			result.Traffic = append(result.Traffic, TrafficStatPoint{pointTs, 0})
		}
	}

	return result, nil
}

type TopTrafficResult struct {
	ID    uint   `gorm:"column:id"`
	Name  string `gorm:"column:name"`
	Value uint64 `gorm:"column:value" json:"value"`
}

func (s *Service) GetTopTraffic(from time.Time, to time.Time, userID uint, limit int, mode string) ([]TopTrafficResult, error) {
	var results []TopTrafficResult

	query := s.Deps.DB.Model(&models.TrafficLog{}).
		Where("bucket_start >= ? AND bucket_start <= ?", from.UTC().Truncate(time.Minute).Unix(), to.Unix())

	switch mode {
	case "files":
		// Rank files
		selectStr := "file_id as id, CAST(SUM(bytes) AS INTEGER) as value"
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}

		err := query.Select(selectStr).
			Group("file_id").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error

		if err != nil {
			return nil, err
		}

		for i := range results {
			var link models.Link
			lookup := s.Deps.DB.Where("file_id = ?", results[i].ID)
			if userID != 0 {
				lookup = lookup.Where("user_id = ?", userID)
			}
			if err := lookup.First(&link).Error; err == nil {
				results[i].Name = link.Name
			} else {
				results[i].Name = "Unknown File"
			}
		}

	case "users":
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}
		err := query.Select("user_id as id, CAST(SUM(bytes) AS INTEGER) as value").
			Group("user_id").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error

		if err != nil {
			return nil, err
		}

		for i := range results {
			var user models.User
			if err := s.Deps.DB.First(&user, results[i].ID).Error; err == nil {
				results[i].Name = user.Username
			} else {
				results[i].Name = "Deleted User"
			}
		}
	}

	return results, nil
}

func (s *Service) GetTopUpload(from time.Time, to time.Time, userID uint, limit int, mode string) ([]TopTrafficResult, error) {
	var results []TopTrafficResult

	query := s.Deps.DB.Model(&models.UploadLog{}).
		Where("CAST(strftime('%s', created_at) AS INTEGER) >= ? AND CAST(strftime('%s', created_at) AS INTEGER) <= ?", from.Unix(), to.Unix())

	switch mode {
	case "files":
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}
		err := query.Select("file_id as id, CAST(SUM(bytes) AS INTEGER) as value").
			Group("file_id").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error

		if err != nil {
			return nil, err
		}

		for i := range results {
			var link models.Link
			lookup := s.Deps.DB.Where("file_id = ?", results[i].ID)
			if userID != 0 {
				lookup = lookup.Where("user_id = ?", userID)
			}
			if err := lookup.First(&link).Error; err == nil {
				results[i].Name = link.Name
			} else {
				results[i].Name = "Unknown File"
			}
		}

	case "users":
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}

		err := query.Select("user_id as id, CAST(SUM(bytes) AS INTEGER) as value").
			Group("user_id").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error

		if err != nil {
			return nil, err
		}

		for i := range results {
			var user models.User
			if err := s.Deps.DB.First(&user, results[i].ID).Error; err == nil {
				results[i].Name = user.Username
			} else {
				results[i].Name = "Deleted User"
			}
		}
	}

	return results, nil
}

func (s *Service) GetTopEncoding(from time.Time, to time.Time, userID uint, limit int, mode string) ([]TopTrafficResult, error) {
	var results []TopTrafficResult

	query := s.Deps.DB.Model(&models.EncodingLog{}).
		Where("CAST(strftime('%s', created_at) AS INTEGER) >= ? AND CAST(strftime('%s', created_at) AS INTEGER) <= ?", from.Unix(), to.Unix())

	switch mode {
	case "files":
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}
		err := query.Select("file_id as id, CAST(SUM(seconds) AS INTEGER) as value").
			Group("file_id").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error
		if err != nil {
			return nil, err
		}
		for i := range results {
			var link models.Link
			lookup := s.Deps.DB.Where("file_id = ?", results[i].ID)
			if userID != 0 {
				lookup = lookup.Where("user_id = ?", userID)
			}
			if err := lookup.First(&link).Error; err == nil {
				results[i].Name = link.Name
			} else {
				results[i].Name = "Unknown File"
			}
		}
	case "users":
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}
		err := query.Select("user_id as id, CAST(SUM(seconds) AS INTEGER) as value").
			Group("user_id").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error
		if err != nil {
			return nil, err
		}
		for i := range results {
			var user models.User
			if err := s.Deps.DB.First(&user, results[i].ID).Error; err == nil {
				results[i].Name = user.Username
			} else {
				results[i].Name = "Deleted User"
			}
		}
	}

	return results, nil
}

func (s *Service) GetTopStorage(userID uint, limit int, mode string) ([]TopTrafficResult, error) {
	var results []TopTrafficResult

	switch mode {
	case "files":
		// Storage per file is the sum of file size + all its qualities + all its audios
		// This is a complex query to do in one shot with GORM efficiently,
		// so we'll approximate by ranking the File table's size or do a join.
		query := s.Deps.DB.Model(&models.File{})
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}

		err := query.Select("id, size as value").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error

		if err != nil {
			return nil, err
		}

		for i := range results {
			var link models.Link
			lookup := s.Deps.DB.Where("file_id = ?", results[i].ID)
			if userID != 0 {
				lookup = lookup.Where("user_id = ?", userID)
			}
			if err := lookup.First(&link).Error; err == nil {
				results[i].Name = link.Name
			} else {
				results[i].Name = "Orphaned File"
			}
		}

	case "users":
		// Sum of all file sizes per user
		query := s.Deps.DB.Model(&models.File{})
		if userID != 0 {
			query = query.Where("user_id = ?", userID)
		}
		err := query.Select("user_id as id, SUM(size) as value").
			Group("user_id").
			Order("value DESC").
			Limit(limit).
			Scan(&results).Error

		if err != nil {
			return nil, err
		}

		for i := range results {
			var user models.User
			if err := s.Deps.DB.First(&user, results[i].ID).Error; err == nil {
				results[i].Name = user.Username
			} else {
				results[i].Name = "Deleted User"
			}
		}
	}

	return results, nil
}
