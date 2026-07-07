# Running & Testing Guide

> Opsi B: Semua video (lokal maupun eksternal) melewati Service Broadcaster sebagai RTP stream.
> Tidak ada shortcut `LocalMP4Source`. Feeder menjembatani MP4 → RTP, Admin menjembatani RTP → WebRTC.

---

## Prasyarat

- Go 1.21+
- `ffprobe` dan `ffmpeg` terinstal (untuk feeder)
- File MP4 di `testdata/`:
  - `testdata/video1.mp4`
  - `testdata/video2.mp4`

```bash
# Cek ffmpeg tersedia
which ffprobe ffmpeg

# Cek Go version
go version
```

---

## Arsitektur

```
Feeder video1 (SSRC 0x1001) ──RTP──►
                                       Service Broadcaster ──RTP──► Admin ──WebRTC──► User Browser
Feeder video2 (SSRC 0x2002) ──RTP──►
```

| Service | Port | Role |
|---|---|---|
| **Service Broadcaster** | UDP `:10010` video, `:10011` audio, HTTP `:8080` API | RTP relay hub |
| **Media Feeder** (×2) | UDP → SB, HTTP `:8081` / `:8082` | MP4 → RTP encoder |
| **Admin Broadcaster** | HTTP `:8000` | RTP → WebRTC bridge |

---

## Menjalankan

Buka 4 terminal:

### Terminal 1 — Service Broadcaster

```bash
cd /root/01-projects/jatis/wa-video-call/webrtc
go run cmd/sb/main.go
```

Output:
```
SB listening on video=192.168.18.22:10010 audio=192.168.18.22:10011
SB API listening on 192.168.18.22:8080
```

### Terminal 2 — Feeder video1

```bash
cd /root/01-projects/jatis/wa-video-call/webrtc
go run cmd/feeder/main.go --file testdata/video1.mp4 --ssrc 0x1001 --api-port 8081
```

Output:
```
Started feeding testdata/video1.mp4 (SSRC=0x1001)
HTTP control API listening on :8081
```

### Terminal 3 — Feeder video2

```bash
cd /root/01-projects/jatis/wa-video-call/webrtc
go run cmd/feeder/main.go --file testdata/video2.mp4 --ssrc 0x2002 --api-port 8082
```

Output:
```
Started feeding testdata/video2.mp4 (SSRC=0x2002)
HTTP control API listening on :8082
```

### Terminal 4 — Admin Broadcaster

```bash
cd /root/01-projects/jatis/wa-video-call/webrtc
go run cmd/admin/main.go
```

Output:
```
Admin Broadcaster starting on :8000
  Service Broadcaster: 192.168.18.22:8080
  RTP port: 15000
  Admin UI: http://localhost:8000/admin/admin.html
  User Broadcast: http://localhost:8000/user-broadcast/user.html
```

---

## Testing

### 1. Cek Service Broadcaster

```bash
# Cek stream yang terdaftar
curl -s http://192.168.18.22:8080/streams | jq
```

Expected:
```json
[
  {"ssrc": 4097, "name": "video1.mp4", "codec": "H.264", "addr": "..."},
  {"ssrc": 8194, "name": "video2.mp4", "codec": "H.264", "addr": "..."}
]
```

```bash
# Cek health
curl -s http://192.168.18.22:8080/health
```

### 2. Cek Feeder

```bash
# Status feeder video1
curl -s http://localhost:8081/status | jq

# Status feeder video2
curl -s http://localhost:8082/status | jq
```

Expected:
```json
{
  "file": "video1.mp4",
  "ssrc": 4097,
  "position": "00:15",
  "looping": true,
  "running": true,
  "video_codec": "h264",
  "video_resolution": "1920x1080"
}
```

### 3. Buka Browser

**Admin UI:** http://localhost:8000/admin/admin.html

- Dropdown akan menampilkan kedua stream (video1.mp4, video2.mp4)
- Pilih stream → klik "Switch Source"
- Status dot berubah: 🟡 switching → 🟢 active

**User Viewer:** http://localhost:8000/user-broadcast/user.html

- Auto-connect ke WebRTC
- Menampilkan stream yang sedang aktif di Admin
- Saat admin switch source, video berubah tanpa reconnect

### 4. Cek Admin State

```bash
# Status source saat ini
curl -s http://localhost:8000/status | jq

# List sources (proxy dari SB)
curl -s http://localhost:8000/sources | jq
```

### 5. Test Switch via API

```bash
# Switch ke video1
curl -X POST http://localhost:8000/switch \
  -H "Content-Type: application/json" \
  -d '{"ssrc": 4097}'

# Switch ke video2
curl -X POST http://localhost:8000/switch \
  -H "Content-Type: application/json" \
  -d '{"ssrc": 8194}'
```

### 6. Konversi SSRC

| Feeder | Flag `--ssrc` | SSRC Decimal | SSRC Hex |
|---|---|---|---|
| video1 | `0x1001` | 4097 | `0x00001001` |
| video2 | `0x2002` | 8194 | `0x00002002` |

---

## Flags Reference

### `cmd/sb` (Service Broadcaster)

| Flag | Default | Description |
|---|---|---|
| `--addr` | `192.168.18.22` | Listen address |
| `--video-port` | `10010` | Video RTP port |
| `--audio-port` | `10011` | Audio RTP port |
| `--api-port` | `8080` | HTTP API port |

### `cmd/feeder` (Media Feeder)

| Flag | Default | Description |
|---|---|---|
| `--sb` | `192.168.18.22` | Service Broadcaster address |
| `--video-port` | `10010` | SB video RTP port |
| `--audio-port` | `10011` | SB audio RTP port |
| `--file` | *(required)* | Path to MP4 file |
| `--ssrc` | `0x1001` | SSRC (hex or decimal) |
| `--loop` | `true` | Loop video on EOF |
| `--api-port` | `8081` | HTTP control API port |

### `cmd/admin` (Admin Broadcaster)

| Flag | Default | Description |
|---|---|---|
| `--sb` | `192.168.18.22` | Service Broadcaster address |
| `--sb-api-port` | `8080` | SB HTTP API port |
| `--port` | `8000` | Admin HTTP server port |
| `--rtp-port` | `15000` | Local UDP port for RTP from SB |

---

## Build Semua

```bash
cd /root/01-projects/jatis/wa-video-call/webrtc
go build -o bin/sb      ./cmd/sb/
go build -o bin/feeder  ./cmd/feeder/
go build -o bin/admin   ./cmd/admin/
```

---

## Troubleshooting

| Masalah | Solusi |
|---|---|
| Feeder error "no video track found" | Cek file MP4 valid dengan `ffprobe <file>` |
| Admin "failed to fetch streams" | SB belum jalan atau SB API port salah |
| User viewer blank | Cek console browser untuk error WebRTC; pastikan STUN server reachable |
| Video freeze saat switch | Normal — bridge menunggu keyframe. Butuh beberapa detik |
| UDP port already in use | Ganti `--port`, `--api-port`, atau `--rtp-port` |
