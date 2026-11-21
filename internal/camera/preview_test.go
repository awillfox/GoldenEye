package camera

import "testing"

func TestPreviewTranscodeCommand(t *testing.T) {
	const tail = " -c:a copy -f rtsp rtsp://127.0.0.1:$RTSP_PORT/$MTX_PATH"

	cpu := previewTranscodeCommand("tapo-43", "")
	wantCPU := "ffmpeg -nostdin -loglevel warning -rtsp_transport tcp -i rtsp://127.0.0.1:$RTSP_PORT/tapo-43" +
		" -c:v libx264 -preset ultrafast -tune zerolatency -profile:v baseline -pix_fmt yuv420p -g 30" + tail
	if cpu != wantCPU {
		t.Errorf("CPU command:\n got %s\nwant %s", cpu, wantCPU)
	}

	gpu := previewTranscodeCommand("tapo-43", "/dev/dri/renderD128")
	wantGPU := "ffmpeg -nostdin -loglevel warning" +
		" -hwaccel vaapi -hwaccel_device /dev/dri/renderD128 -hwaccel_output_format vaapi" +
		" -rtsp_transport tcp -i rtsp://127.0.0.1:$RTSP_PORT/tapo-43" +
		" -c:v h264_vaapi -low_power 1 -profile:v constrained_baseline -g 30 -bf 0" + tail
	if gpu != wantGPU {
		t.Errorf("VAAPI command:\n got %s\nwant %s", gpu, wantGPU)
	}
}
