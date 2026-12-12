package helpers

// MediaInputOptions restricts probing to standalone containers. FFmpeg uses
// the full comma-separated demuxer name for mov and matroska.
func MediaInputOptions() []string {
	return []string{"-protocol_whitelist", "file", "-format_whitelist", "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi,mpegts,asf,mpeg,flv,mxf,ogg,rm,dv,m4v,h264,hevc,av1"}
}
