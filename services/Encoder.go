package services

import (
	"ch/kirari04/videocms/background"
	"ch/kirari04/videocms/config"
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"

	"os"
	"os/exec"

	"path/filepath"

	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

type ActiveEncoding struct {
	Task   EncodingTask
	Cancel context.CancelFunc
}

type EncodingTask struct {
	Type      string
	FileID    uint
	FileUUID  string
	StorageID string
	ID        uint // qualityID | audioID | subID
	Name      string
}

type IwithProcess interface {
	SetProcess(float64)
	GetProcess() float64
	Save(DB *gorm.DB) *gorm.DB
}

func (w *WorkerGroup) Encoder(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	cfg := w.Config()
	w.encoderLogf(
		"scheduler_started",
		"enabled=%t max_concurrent=%d",
		encodingEnabled(cfg),
		maxRunningEncodes(cfg),
	)

	for {
		if encodingEnabled(w.Config()) {
			w.loadEncodingTasks(ctx)
		}

		interval := w.encoderPollInterval
		if interval <= 0 {
			interval = time.Second * 10
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-w.encoderConfigChanged:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// NotifyEncoderConfigChanged applies EncodingEnabled and MaxRunningEncodes
// changes immediately. In-flight encodes are allowed to finish; disabling the
// encoder only prevents new work from being claimed.
func (w *WorkerGroup) NotifyEncoderConfigChanged() {
	cfg := w.Config()
	w.encoderLogf(
		"configuration_updated",
		"enabled=%t max_concurrent=%d",
		encodingEnabled(cfg),
		maxRunningEncodes(cfg),
	)
	w.wakeEncoder()
}

func encodingEnabled(cfg config.Config) bool {
	return cfg.EncodingEnabled != nil && *cfg.EncodingEnabled
}

func maxRunningEncodes(cfg config.Config) int {
	if cfg.MaxRunningEncodes < 1 {
		return 1
	}
	return int(cfg.MaxRunningEncodes)
}

func (w *WorkerGroup) wakeEncoder() {
	if w.encoderConfigChanged == nil {
		return
	}
	select {
	case w.encoderConfigChanged <- struct{}{}:
	default:
	}
}

func (w *WorkerGroup) availableEncodingSlots() int {
	w.encoderMu.Lock()
	defer w.encoderMu.Unlock()

	cfg := w.Config()
	if !encodingEnabled(cfg) {
		return 0
	}
	available := maxRunningEncodes(cfg) - w.activeEncodingJobs
	if available < 0 {
		return 0
	}
	return available
}

func (w *WorkerGroup) tryReserveEncodingSlot() bool {
	w.encoderMu.Lock()
	defer w.encoderMu.Unlock()

	cfg := w.Config()
	if !encodingEnabled(cfg) || w.activeEncodingJobs >= maxRunningEncodes(cfg) {
		return false
	}
	w.activeEncodingJobs++
	return true
}

func (w *WorkerGroup) releaseEncodingSlot() {
	w.encoderMu.Lock()
	if w.activeEncodingJobs > 0 {
		w.activeEncodingJobs--
	}
	w.encoderMu.Unlock()
	w.wakeEncoder()
}

func (w *WorkerGroup) ResetEncodingState() {
	if res := w.deps.DB.
		Model(&models.Quality{}).
		Where(&models.Quality{
			Encoding: true,
		}, "Encoding").
		Or("progress > ?", 0).
		Updates(map[string]interface{}{"encoding": false, "progress": 0}); res.Error != nil {
		w.encoderLogf("state_reset_failed", "task_type=quality error=%q", res.Error)
	}

	if res := w.deps.DB.
		Model(&models.Audio{}).
		Where(&models.Audio{
			Encoding: true,
		}, "Encoding").
		Or("progress > ?", 0).
		Updates(map[string]interface{}{"encoding": false, "progress": 0}); res.Error != nil {
		w.encoderLogf("state_reset_failed", "task_type=audio error=%q", res.Error)
	}

	if res := w.deps.DB.
		Model(&models.Subtitle{}).
		Where(&models.Subtitle{
			Encoding: true,
		}, "Encoding").
		Or("progress > ?", 0).
		Updates(map[string]interface{}{"encoding": false, "progress": 0}); res.Error != nil {
		w.encoderLogf("state_reset_failed", "task_type=subtitle error=%q", res.Error)
	}
}

func (w *WorkerGroup) loadEncodingTasks(ctx context.Context) {
	available := w.availableEncodingSlots()
	if available == 0 {
		return
	}
	if available > 10 {
		available = 10
	}

	// we want to encode the subtitles first, then audio and in the end the qualities
	// SUBTITLES
	var encodingSubs []models.Subtitle
	result := w.deps.DB.
		Model(&models.Subtitle{}).
		Joins("JOIN files ON files.id = subtitles.file_id").
		Preload("File").
		Where("files.storage_state = ?", models.FileStorageAvailable).
		Where(&models.Subtitle{
			Encoding: false,
			Ready:    false,
			Failed:   false,
		}, "Encoding", "Ready", "Failed").
		Order("subtitles.id ASC").
		Limit(available).
		Find(&encodingSubs)
	if result.Error != nil {
		w.encoderLogf("queue_load_failed", "task_type=subtitle error=%q", result.Error)
		return
	}

	if len(encodingSubs) > 0 {
		w.encoderLogf("queue_loaded", "task_type=subtitle count=%d", len(encodingSubs))
	}

	for i := range encodingSubs {
		v := &encodingSubs[i]
		if !w.tryReserveEncodingSlot() {
			return
		}
		task := EncodingTask{
			Type:      "subtitle",
			FileID:    v.FileID,
			FileUUID:  v.File.UUID,
			StorageID: v.File.StorageID,
			ID:        v.ID,
			Name:      v.Name,
		}
		v.Encoding = true
		if result := v.Save(w.deps.DB); result.Error != nil {
			w.releaseEncodingSlot()
			w.encodingTaskLog("task_claim_failed", task, time.Time{}, result.Error)
			continue
		}
		w.startEncodingTask(ctx, task)
		available--
	}

	// AUDIOS
	var encodingAudios []models.Audio
	if available > 0 {
		result = w.deps.DB.
			Model(&models.Audio{}).
			Joins("JOIN files ON files.id = audios.file_id").
			Preload("File").
			Where("files.storage_state = ?", models.FileStorageAvailable).
			Where(&models.Audio{
				Encoding: false,
				Ready:    false,
				Failed:   false,
			}, "Encoding", "Ready", "Failed").
			Order("audios.id ASC").
			Limit(available).
			Find(&encodingAudios)
		if result.Error != nil {
			w.encoderLogf("queue_load_failed", "task_type=audio error=%q", result.Error)
			return
		}
	}

	if len(encodingAudios) > 0 {
		w.encoderLogf("queue_loaded", "task_type=audio count=%d", len(encodingAudios))
	}

	for i := range encodingAudios {
		v := &encodingAudios[i]
		if !w.tryReserveEncodingSlot() {
			return
		}
		task := EncodingTask{
			Type:      "audio",
			FileID:    v.FileID,
			FileUUID:  v.File.UUID,
			StorageID: v.File.StorageID,
			ID:        v.ID,
			Name:      v.Name,
		}
		v.Encoding = true
		if result := v.Save(w.deps.DB); result.Error != nil {
			w.releaseEncodingSlot()
			w.encodingTaskLog("task_claim_failed", task, time.Time{}, result.Error)
			continue
		}
		w.startEncodingTask(ctx, task)
		available--
	}

	// QUALITYS
	var encodingQualitys []models.Quality
	if available > 0 {
		result = w.deps.DB.
			Model(&models.Quality{}).
			Joins("JOIN files ON files.id = qualities.file_id").
			Preload("File").
			Where("files.storage_state = ?", models.FileStorageAvailable).
			Where(&models.Quality{
				Encoding: false,
				Ready:    false,
				Failed:   false,
			}, "Encoding", "Ready", "Failed").
			Order("qualities.id ASC").
			Limit(available).
			Find(&encodingQualitys)
		if result.Error != nil {
			w.encoderLogf("queue_load_failed", "task_type=quality error=%q", result.Error)
			return
		}
	}

	if len(encodingQualitys) > 0 {
		w.encoderLogf("queue_loaded", "task_type=quality count=%d", len(encodingQualitys))
	}

	for i := range encodingQualitys {
		v := &encodingQualitys[i]
		if !w.tryReserveEncodingSlot() {
			return
		}
		task := EncodingTask{
			Type:      "quality",
			FileID:    v.FileID,
			FileUUID:  v.File.UUID,
			StorageID: v.File.StorageID,
			ID:        v.ID,
			Name:      v.Name,
		}
		v.Encoding = true
		if result := v.Save(w.deps.DB); result.Error != nil {
			w.releaseEncodingSlot()
			w.encodingTaskLog("task_claim_failed", task, time.Time{}, result.Error)
			continue
		}
		w.startEncodingTask(ctx, task)
		available--
	}
}

func (w *WorkerGroup) startEncodingTask(ctx context.Context, task EncodingTask) {
	go func() {
		defer w.releaseEncodingSlot()
		taskCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		w.addActiveEncoding(ActiveEncoding{Task: task, Cancel: cancel})
		defer w.deleteActiveEncoding(task)

		started := time.Now()
		w.encodingTaskLog("task_started", task, time.Time{}, nil)

		var err error
		if w.encodingTaskRunner != nil {
			err = w.encodingTaskRunner(taskCtx, task)
		} else {
			err = w.runEncode(taskCtx, task)
		}
		if err != nil {
			w.encodingTaskLog("task_failed", task, started, err)
			return
		}
		w.encodingTaskLog("task_completed", task, started, nil)
	}()
}

func (w *WorkerGroup) runEncode(ctx context.Context, encodingTaskInformation EncodingTask) error {
	switch encodingTaskInformation.Type {
	case "quality":
		var encodingTask models.Quality
		if result := w.deps.DB.Preload("File").First(&encodingTask, encodingTaskInformation.ID); result.Error != nil {
			return fmt.Errorf("load quality task: %w", result.Error)
		}
		return w.runEncodeQuality(ctx, encodingTask, encodingTaskInformation)
	case "audio":
		var encodingTask models.Audio
		if result := w.deps.DB.Preload("File").First(&encodingTask, encodingTaskInformation.ID); result.Error != nil {
			return fmt.Errorf("load audio task: %w", result.Error)
		}
		return w.runEncodeAudio(ctx, encodingTask, encodingTaskInformation)
	case "subtitle":
		var encodingTask models.Subtitle
		if result := w.deps.DB.Preload("File").First(&encodingTask, encodingTaskInformation.ID); result.Error != nil {
			return fmt.Errorf("load subtitle task: %w", result.Error)
		}
		return w.runEncodeSub(ctx, encodingTask, encodingTaskInformation)
	default:
		return fmt.Errorf("unsupported encoding task type %q", encodingTaskInformation.Type)
	}
}

func (w *WorkerGroup) runEncodeQuality(ctx context.Context, encodingTask models.Quality, task EncodingTask) error {
	// we check if the original file has been deleted during the waittime
	exists, err := w.originalFileExists(encodingTask.FileID)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("check source file: %w", err))
	}
	if !exists {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("source file was deleted before encoding started"))
	}

	totalDuration := encodingTask.File.Duration
	absFileInput, cleanupInput, err := w.materializeEncodingSource(ctx, encodingTask.File)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("prepare source: %w", err))
	}
	defer w.cleanupEncodingResource(task, "source", cleanupInput)
	absFolderOutput, cleanupOutput, err := w.encodingOutputDirectory(ctx, "encode-quality", encodingTask.Path)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("prepare output workspace: %w", err))
	}
	defer w.cleanupEncodingResource(task, "output workspace", cleanupOutput)

	if encodingTask.Type != "hls" || !models.ValidBitrate(encodingTask.VideoBitrate) {
		return w.failEncodingTask(&encodingTask, errors.New("invalid quality type or video bitrate"))
	}
	number := strings.TrimRight(encodingTask.VideoBitrate, "kKmM")
	rate, _ := strconv.Atoi(number)
	args := append(helpers.MediaInputOptions(), "-i", absFileInput, "-sn", "-an", "-c:v", "libx264", "-profile:v", encodingTask.Profile, "-level:v", encodingTask.Level,
		"-pix_fmt", "yuv420p", "-crf", fmt.Sprint(encodingTask.Crf), "-maxrate", encodingTask.VideoBitrate, "-bufsize", strconv.Itoa(rate*2)+strings.TrimPrefix(encodingTask.VideoBitrate, number))
	if encodingTask.AvgFrameRate > 0 {
		args = append(args, "-r", fmt.Sprintf("%.4f", encodingTask.AvgFrameRate))
	}
	args = append(args, "-force_key_frames", "expr:gte(t,n_forced*4)", "-flags", "+cgop", "-s", fmt.Sprintf("%dx%d", encodingTask.Width, encodingTask.Height), "-sc_threshold", "0", "-hls_flags", "independent_segments")
	args = append(args, "-f", "hls", "-hls_time", "4", "-hls_playlist_type", "vod", "-hls_segment_type", "mpegts", "-hls_list_size", "0", "-start_number", "0", filepath.Join(absFolderOutput, encodingTask.OutputFile))
	start := time.Now()
	if err := w.runMediaCommand(ctx, args, totalDuration, &encodingTask, task); err != nil {
		return w.failEncodingTask(&encodingTask, err)
	}
	if !background.BeginCommit(ctx, "Publishing encoded quality") {
		return context.Canceled
	}
	if w.deps.Storage != nil && w.deps.Storage.Layout() != nil {
		prefix, err := w.deps.Storage.Layout().VideoPrefix(encodingTask.File.UUID, encodingTask.Name)
		if err == nil {
			err = w.publishEncodingOutput(ctx, encodingTask.File, prefix, absFolderOutput)
		}
		if err != nil {
			return w.failEncodingTask(&encodingTask, fmt.Errorf("publish output: %w", err))
		}
	}
	duration := time.Since(start).Seconds()
	w.logic.TrackEncoding(encodingTask.File.UserID, encodingTask.FileID, "quality", duration)

	qualitySize, err := dirSize(absFolderOutput)
	if err != nil {
		w.encodingTaskLog("output_size_failed", task, time.Time{}, err)
	}

	encodingTask.Size = qualitySize
	return w.completeEncodingTask(&encodingTask)
}

func (w *WorkerGroup) runEncodeAudio(ctx context.Context, encodingTask models.Audio, task EncodingTask) error {
	// we check if the original file has been deleted during the waittime
	exists, err := w.originalFileExists(encodingTask.FileID)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("check source file: %w", err))
	}
	if !exists {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("source file was deleted before encoding started"))
	}

	totalDuration := encodingTask.File.Duration
	absFileInput, cleanupInput, err := w.materializeEncodingSource(ctx, encodingTask.File)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("prepare source: %w", err))
	}
	defer w.cleanupEncodingResource(task, "source", cleanupInput)
	absFolderOutput, cleanupOutput, err := w.encodingOutputDirectory(ctx, "encode-audio", encodingTask.Path)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("prepare output workspace: %w", err))
	}
	defer w.cleanupEncodingResource(task, "output workspace", cleanupOutput)

	if encodingTask.Type != "hls" {
		return w.failEncodingTask(&encodingTask, errors.New("unsupported audio encoding type"))
	}
	args := append(helpers.MediaInputOptions(), "-i", absFileInput, "-sn", "-vn", "-map", fmt.Sprintf("0:a:%d", encodingTask.Index), "-af", "aformat=channel_layouts=7.1|5.1|stereo", "-c:a", encodingTask.Codec)
	args = append(args, "-f", "hls", "-hls_time", "4", "-hls_playlist_type", "vod", "-hls_segment_type", "mpegts", "-hls_list_size", "0", "-start_number", "0", filepath.Join(absFolderOutput, encodingTask.OutputFile))
	start := time.Now()
	if err := w.runMediaCommand(ctx, args, totalDuration, &encodingTask, task); err != nil {
		return w.failEncodingTask(&encodingTask, err)
	}
	if !background.BeginCommit(ctx, "Publishing encoded audio") {
		return context.Canceled
	}
	if w.deps.Storage != nil && w.deps.Storage.Layout() != nil {
		prefix, err := w.deps.Storage.Layout().AudioPrefix(encodingTask.File.UUID, encodingTask.UUID)
		if err == nil {
			err = w.publishEncodingOutput(ctx, encodingTask.File, prefix, absFolderOutput)
		}
		if err != nil {
			return w.failEncodingTask(&encodingTask, fmt.Errorf("publish output: %w", err))
		}
	}
	duration := time.Since(start).Seconds()
	w.logic.TrackEncoding(encodingTask.File.UserID, encodingTask.FileID, "audio", duration)

	return w.completeEncodingTask(&encodingTask)
}

func (w *WorkerGroup) runEncodeSub(ctx context.Context, encodingTask models.Subtitle, task EncodingTask) error {
	// we check if the original file has been deleted during the waittime
	exists, err := w.originalFileExists(encodingTask.FileID)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("check source file: %w", err))
	}
	if !exists {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("source file was deleted before encoding started"))
	}

	totalDuration := encodingTask.File.Duration
	absFileInput, cleanupInput, err := w.materializeEncodingSource(ctx, encodingTask.File)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("prepare source: %w", err))
	}
	defer w.cleanupEncodingResource(task, "source", cleanupInput)
	absFolderOutput, cleanupOutput, err := w.encodingOutputDirectory(ctx, "encode-subtitle", encodingTask.Path)
	if err != nil {
		return w.failEncodingTask(&encodingTask, fmt.Errorf("prepare output workspace: %w", err))
	}
	defer w.cleanupEncodingResource(task, "output workspace", cleanupOutput)

	if encodingTask.Type != "ass" && encodingTask.Type != "vtt" {
		return w.failEncodingTask(&encodingTask, errors.New("unsupported subtitle encoding type"))
	}
	var args []string

	if encodingTask.OriginalCodec == "hdmv_pgs_subtitle" {
		cfg := w.Config()
		if cfg.EnablePluginPgsServer == nil || *cfg.EnablePluginPgsServer == false {
			return w.failEncodingTask(
				&encodingTask,
				fmt.Errorf("PGS subtitle preprocessing is disabled"),
			)
		}

		// prepocess pgs
		if err := w.prepocessPgs(ctx, encodingTask, absFolderOutput, &absFileInput); err != nil {
			return w.failEncodingTask(&encodingTask, fmt.Errorf("preprocess PGS subtitle: %w", err))
		}
		preprocessedInput := absFileInput
		defer w.cleanupEncodingResource(task, "preprocessed subtitle", func() error {
			return os.Remove(preprocessedInput)
		})

		args = []string{"-protocol_whitelist", "file", "-f", "srt", "-i", absFileInput}
	} else {
		args = append(helpers.MediaInputOptions(), "-i", absFileInput, "-an", "-vn", "-map", fmt.Sprintf("0:s:%d", encodingTask.Index))
	}
	args = append(args, "-c:s", encodingTask.Codec, filepath.Join(absFolderOutput, encodingTask.OutputFile))
	start := time.Now()
	if err := w.runMediaCommand(ctx, args, totalDuration, &encodingTask, task); err != nil {
		return w.failEncodingTask(&encodingTask, err)
	}
	if !background.BeginCommit(ctx, "Publishing encoded subtitle") {
		return context.Canceled
	}
	if w.deps.Storage != nil && w.deps.Storage.Layout() != nil {
		prefix, err := w.deps.Storage.Layout().SubtitlePrefix(encodingTask.File.UUID, encodingTask.UUID)
		if err == nil {
			err = w.publishEncodingOutput(ctx, encodingTask.File, prefix, absFolderOutput)
		}
		if err != nil {
			return w.failEncodingTask(&encodingTask, fmt.Errorf("publish output: %w", err))
		}
	}
	duration := time.Since(start).Seconds()
	w.logic.TrackEncoding(encodingTask.File.UserID, encodingTask.FileID, "sub", duration)

	return w.completeEncodingTask(&encodingTask)
}

// Let os/exec own and drain both pipes, including on early exits.
func (w *WorkerGroup) runMediaCommand(ctx context.Context, args []string, duration float64, media IwithProcess, task EncodingTask) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", append([]string{"-nostdin", "-y", "-progress", "pipe:1"}, args...)...)
	diagnostics := newEncodingDiagnosticTail(8192)
	cmd.Stderr = diagnostics
	cmd.Stdout = &progressWriter{duration: duration, report: func(value float64) {
		media.SetProcess(value)
		background.ReportProgress(ctx, value, "Encoding media")
		if result := media.Save(w.deps.DB); result.Error != nil {
			w.encodingTaskLog("progress_persist_failed", task, time.Time{}, result.Error)
		}
	}}
	if err := cmd.Run(); err != nil {
		return ffmpegEncodingError(ctx, err, diagnostics)
	}
	return nil
}

type progressWriter struct {
	pending        string
	duration, last float64
	report         func(float64)
}

func (w *progressWriter) Write(data []byte) (int, error) {
	w.pending += string(data)
	for {
		line, rest, ok := strings.Cut(w.pending, "\n")
		if !ok {
			if len(w.pending) > 4096 {
				w.pending = ""
			}
			break
		}
		w.pending = rest
		var value float64
		if micros, ok := strings.CutPrefix(line, "out_time_ms="); ok && w.duration > 0 {
			n, err := strconv.ParseInt(micros, 10, 64)
			if err != nil {
				continue
			}
			value = min(float64(n)/1e6/w.duration, 1)
		} else if line == "progress=end" {
			value = 1
		}
		if (value == 1 && w.last < 1) || value >= w.last+0.01 {
			w.last = value
			w.report(value)
		}
	}
	return len(data), nil
}

func (w *WorkerGroup) originalFileExists(fileID uint) (bool, error) {
	if res := w.deps.DB.First(&models.File{}, fileID); res.Error != nil {
		if errors.Is(res.Error, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, res.Error
	}
	return true, nil
}

func (w *WorkerGroup) addActiveEncoding(encoding ActiveEncoding) {
	w.activeEncodingsMu.Lock()
	w.activeEncodings = append(w.activeEncodings, encoding)
	w.activeEncodingsMu.Unlock()
}

func (w *WorkerGroup) cancelActiveEncodingsForFile(fileID uint, reason string) int {
	w.activeEncodingsMu.Lock()
	encodings := make([]ActiveEncoding, 0)
	for _, encoding := range w.activeEncodings {
		if encoding.Task.FileID == fileID {
			encodings = append(encodings, encoding)
		}
	}
	w.activeEncodingsMu.Unlock()

	for _, encoding := range encodings {
		w.encoderLogf(
			"task_cancel_requested",
			"task_type=%s file_id=%d file_uuid=%q task_id=%d task_name=%q storage_id=%q reason=%q",
			encoding.Task.Type,
			encoding.Task.FileID,
			encoding.Task.FileUUID,
			encoding.Task.ID,
			encoding.Task.Name,
			encoding.Task.StorageID,
			reason,
		)
		if encoding.Cancel != nil {
			encoding.Cancel()
		}
	}
	return len(encodings)
}

func (w *WorkerGroup) deleteActiveEncoding(task EncodingTask) {
	w.activeEncodingsMu.Lock()
	defer w.activeEncodingsMu.Unlock()

	foundIndex := -1
	for i, v := range w.activeEncodings {
		if v.Task.FileID == task.FileID && v.Task.ID == task.ID && v.Task.Type == task.Type {
			foundIndex = i
		}
	}
	if foundIndex < 0 {
		w.encoderLogf(
			"active_task_unregister_failed",
			"task_type=%s file_id=%d task_id=%d",
			task.Type,
			task.FileID,
			task.ID,
		)
		return
	}

	w.activeEncodings = removeFromArray(w.activeEncodings, foundIndex)
}

func (w *WorkerGroup) prepocessPgs(ctx context.Context, encodingTask models.Subtitle, absFolderOutput string, absFileInput *string) error {

	ffmpegOutputFile := fmt.Sprintf("%s.sup", encodingTask.OutputFile)
	ffmpegOutputFilePath := fmt.Sprintf("%s/%s", absFolderOutput, ffmpegOutputFile)
	pgsOutputFilePath := fmt.Sprintf("%s/%s.srt", absFolderOutput, encodingTask.OutputFile)
	defer os.Remove(ffmpegOutputFilePath)

	args := append(helpers.MediaInputOptions(), "-nostdin", "-y", "-i", *absFileInput, "-an", "-vn", "-map", fmt.Sprintf("0:s:%d", encodingTask.Index), "-c:s", "copy", ffmpegOutputFilePath)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	diagnostics := newEncodingDiagnosticTail(8192)
	cmd.Stdout = diagnostics
	cmd.Stderr = diagnostics
	if err := cmd.Run(); err != nil {
		return ffmpegEncodingError(ctx, err, diagnostics)
	}

	pgsFile, err := os.Open(ffmpegOutputFilePath)
	if err != nil {
		return fmt.Errorf("open extracted PGS subtitle: %w", err)
	}
	defer pgsFile.Close()

	requestCtx, cancel := context.WithTimeout(ctx, time.Minute*5)
	defer cancel()

	body, writer := io.Pipe()
	defer body.Close()
	form := multipart.NewWriter(writer)
	cfg := w.Config()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, cfg.PluginPgsServer, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	go func() {
		part, err := form.CreateFormFile("file", "subtitle.sup")
		if err == nil {
			_, err = io.Copy(part, pgsFile)
		}
		if err == nil {
			err = form.Close()
		}
		writer.CloseWithError(err)
	}()
	res, err := DoPGSRequest(request, cfg.LegacyPGSURL)
	if err != nil {
		return fmt.Errorf("send PGS subtitle: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("PGS service returned HTTP %d", res.StatusCode)
	}
	const limit = 16 << 20
	subtitle, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(subtitle) > limit {
		return errors.New("invalid or oversized PGS response")
	}
	if err := os.WriteFile(pgsOutputFilePath, subtitle, 0600); err != nil {
		return err
	}
	*absFileInput = pgsOutputFilePath
	return nil
}

func dirSize(path string) (int64, error) {
	var size int64
	err := filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			size += info.Size()
		}
		return err
	})
	return size, err
}

func removeFromArray[T any](s []T, i int) []T {
	if len(s) == 0 || len(s) <= i || i < 0 {
		return s
	}
	s[i] = s[len(s)-1]
	return s[:len(s)-1]
}
