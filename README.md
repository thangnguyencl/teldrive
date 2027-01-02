# Teldrive

Teldrive là công cụ tự lưu trữ giúp quản lý tệp trên Telegram bằng tài khoản Telegram của bạn: tải lên, tải xuống, phát trực tiếp, chia sẻ tệp, quản lý theo thư mục — kèm giao diện web và hỗ trợ Rclone.

Bản fork này đóng gói sẵn Docker image (kèm giao diện tiếng Việt) và bổ sung đăng nhập bằng tài khoản/mật khẩu, sao lưu/khôi phục dữ liệu, kết nối lại Telegram bằng OTP và các sửa lỗi tải tệp. **Bạn chỉ cần pull image và cấu hình — không cần build.**

---

## 1. Tính năng của bản fork

### 1.1. Đăng nhập bằng tên người dùng / mật khẩu

- Bật `password-auth = true` trong `config.toml`.
- **Lần đầu tiên (chưa có người dùng)**: giao diện hiện trình hướng dẫn tạo tài khoản quản trị (tên đăng nhập, tên hiển thị, mật khẩu ≥ 8 ký tự), sau đó xác thực Telegram **một lần** bằng QR hoặc mã OTP. Máy chủ tạo tài khoản với mật khẩu đã băm bcrypt và lưu phiên Telegram để các lần sau không cần Telegram nữa.
- **Các lần sau**: chỉ cần đăng nhập bằng tên người dùng + mật khẩu.
- Để `password-auth = false` (mặc định) thì giữ nguyên đăng nhập Telegram như bản gốc.

### 1.2. Giao diện tiếng Việt

- Toàn bộ giao diện đã dịch sang tiếng Việt và được nhúng sẵn trong image.
- Hỗ trợ điện thoại: bố cục responsive, thanh tab cuộn ngang, bottom nav không rớt chữ, menu ấn giữ (bottom sheet) nằm trên thanh điều hướng, các nút dùng phản hồi chạm native.

### 1.3. Sao lưu và khôi phục dữ liệu

Trang **Cài đặt → Sao lưu**:
- **Xuất gói sao lưu (.tar.gz)**: gồm `manifest.json`, `metadata.json` (cây thư mục, tệp, parts/message_id, kênh — không chứa `password_hash`), `CONFIG_README.txt`.
- **Tùy chọn "Kèm dump PostgreSQL"**: thêm `postgres.dump` (SQL dump đầy đủ do `pg_dump`) — chứa mọi bảng/cột kể cả `users.password_hash`, `files.topic_id`, `scan_tasks`, `channels`, `uploads`, `bots`, `kv`, `file_shares`, `events`.
- **Gửi bản sao lưu lên kênh Telegram**: chọn kênh (danh sách trong tab **Tài khoản**) hoặc nhập Channel/Chat ID riêng (hỗ trợ cả `-100xxxxxxxxxx` và ID kênh trong Teldrive). Máy chủ đóng gói và upload trực tiếp bằng phiên MTProto của tài khoản (không giới hạn 50 MB Bot API, không phụ thuộc Cloudflare); tiến trình chạy nền và hiển thị từng bước. Tên tệp chuẩn `teldrive-backup_<YYYYMMDD-HHMMSS>_<meta|pgdump>.tar.gz`, caption chứa phiên bản, thời gian, cờ `postgres.dump`, dung lượng, `sha256`. Kết quả báo kênh, Message ID, tên tệp, dung lượng, SHA-256.
- **Khôi phục**: chọn file `.tar.gz` từ máy, hoặc bấm **"Tự tìm bản sao lưu mới nhất trên kênh"** để quét lịch sử kênh, xem trước (tên tệp, thời gian, dung lượng, có `postgres.dump`, SHA-256) rồi xác nhận tải về & khôi phục.
- Khi khôi phục: dữ liệu được gán lại cho quản trị viên đang đăng nhập; tùy chọn **"Khôi phục kèm DB dump (ghi đè CSDL hiện tại)"** để nạp lại `postgres.dump` bằng `psql` trước khi áp metadata.
- Giao diện cảnh báo nếu thiếu quyền kênh Telegram hoặc thiếu phiên Telegram.

> **Bảo mật**: gói kèm `postgres.dump` chứa `password_hash`, token bot/session, `kv`… — chỉ gửi vào **kênh riêng tư** do bạn quản trị. Endpoint gửi kênh từ chối `include_secrets = true` (không bao giờ đưa `jwt.secret`/`encryption-key` lên Telegram).

### 1.4. Đăng nhập lại / kết nối lại Telegram bằng OTP

- Dùng khi phiên Telegram hết hạn hoặc sau khi khôi phục dữ liệu sang máy chủ mới.
- Nút **"Đăng nhập lại Telegram (OTP)"** tại **Cài đặt → Tài khoản** và **"Kết nối lại Telegram (OTP)"** tại **Cài đặt → Sao lưu**: nhập SĐT → OTP → mật khẩu 2FA (nếu tài khoản Telegram có 2FA). Chỉ cập nhật phiên Telegram của đúng user đang đăng nhập; `password_hash` và dữ liệu tệp/kênh giữ nguyên.

### 1.5. Sửa lỗi tải/phát tệp và đồng bộ migration

- Giao diện dùng đúng endpoint `/api/files/{id}/content` và `/api/shares/{id}/files/{fileId}/content` (xác thực bằng cookie), tải file lưu tên `teldrive-backup-YYYYMMDD-HHMMSS.tar.gz` đúng trên điện thoại.
- Bổ sung đầy đủ migration còn thiếu (`auth_sessions_v2`, `api_keys`, `periodic_jobs`, `password_auth`, ...).
- **Lưu ý**: migration `auth_sessions_v2` sẽ `TRUNCATE bảng sessions` — nếu nâng cấp từ bản cũ, các phiên Telegram đã lưu sẽ bị xoá, cần đăng nhập Telegram lại một lần. Hãy sao lưu CSDL trước khi nâng cấp.
- Sửa lỗi truy vấn danh sách bot để tab Tài khoản hiển thị đủ bot.

---

## 2. Cài đặt chỉ với Docker (không cần tự build)

### 2.1. Yêu cầu

- Ubuntu 20.04 trở lên / Linux có Docker Engine + Docker Compose plugin.
- Một tài khoản Telegram; `app-id`/`app-hash` lấy tại https://my.telegram.org (API development tools).

Cài Docker (Ubuntu):

```sh
sudo apt-get update
sudo apt-get install -y ca-certificates curl gnupg
sudo install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/ubuntu/gpg | sudo gpg --dearmor -o /etc/apt/keyrings/docker.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.gpg] \
  https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
  | sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
sudo apt-get update
sudo apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
```

### 2.2. Chạy image có sẵn trên GHCR

Image: **`ghcr.io/thangnguyencl/teldrive:latest`** (kèm tag `main`, `sha-<commit>`).

```sh
sudo mkdir -p /opt/teldrive && cd /opt/teldrive
```

`docker-compose.yml`:

```yaml
services:
  teldrive:
    image: ghcr.io/thangnguyencl/teldrive:latest
    restart: always
    container_name: teldrive
    networks:
      - postgres
    volumes:
      - ./config.toml:/config.toml:ro
      - ./storage.db:/storage.db:rw
    ports:
      - "8081:8080"
    depends_on:
      db:
        condition: service_healthy

  db:
    image: groonga/pgroonga:latest-alpine-17
    container_name: postgres_db
    restart: always
    networks:
      - postgres
    environment:
      - POSTGRES_USER=teldrive
      - POSTGRES_PASSWORD=change-me
      - POSTGRES_DB=postgres
    volumes:
      - postgres_data:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD", "pg_isready", "-U", "teldrive", "-d", "postgres"]
      interval: 10s
      timeout: 5s
      retries: 10
      start_period: 10s

networks:
  postgres:
    external: true

volumes:
  postgres_data:
    external: true
```

```sh
docker network create postgres
docker volume create postgres_data
```

### 2.3. Tạo `config.toml`

```toml
[db]
data-source = "postgres://teldrive:change-me@postgres_db/postgres?sslmode=disable"

[jwt]
password-auth = true
allowed-users = []              # Trống = cho phép mọi tài khoản Telegram (như bản gốc). Điền username Telegram để giới hạn.
secret = "<chuỗi bí mật ngẫu nhiên: openssl rand -hex 32>"
session-time = "30d"

[tg.uploads]
encryption-key = "<khóa mã hóa tệp — giữ nguyên khi nâng cấp>"

[tg]
app-id = <Telegram API ID>
app-hash = "<Telegram API Hash>"
```

- Có thể đặt bằng biến môi trường: `TELDRIVE_JWT_PASSWORD_AUTH=true`, `TELDRIVE_JWT_SECRET=...`, `TELDRIVE_DB_DATA_SOURCE=...`, `TELDRIVE_TG_UPLOADS_ENCRYPTION_KEY=...`.
- **Giữ nguyên** `jwt.secret`, `tg.uploads.encryption-key`, `tg.app-id`/`app-hash` khi nâng cấp.

### 2.4. Khởi động

```sh
docker compose up -d
docker compose ps
docker logs -f teldrive
```

- Mở giao diện: `http://<ip-máy-chủ>:8081`.
- **Tạo tài khoản quản trị lần đầu** (khi `password-auth = true` và chưa có user): nhập tên đăng nhập, tên hiển thị, mật khẩu (≥ 8 ký tự) → chọn QR hoặc Phone → OTP (và mật khẩu 2FA nếu có) → hoàn tất. Các lần sau đăng nhập bằng tên đăng nhập + mật khẩu.
- Nếu để `password-auth = false`: đăng nhập Telegram như bản gốc.

### 2.5. Nâng cấp lên bản mới

```sh
cd /opt/teldrive
docker compose pull teldrive
docker compose up -d --no-deps teldrive
docker logs teldrive --tail 30
```

### 2.6. Đưa lên tên miền riêng (HTTPS)

Đặt Teldrive sau reverse proxy có HTTPS (Nginx/Caddy/Cloudflare Tunnel) trỏ về `127.0.0.1:8081`; giữ tiêu đề `Host`, `X-Forwarded-Proto`, `X-Forwarded-For`, `Upgrade`, `Connection` để WebSocket và tải/upload tệp lớn hoạt động.

Ví dụ Nginx:

```nginx
server {
    listen 443 ssl;
    server_name cloud.example.com;
    # ssl_certificate / ssl_certificate_key ...

    client_max_body_size 20g;
    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;

    location / {
        proxy_pass http://127.0.0.1:8081;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
        proxy_request_buffering off;
    }
}
```

---

## 3. Sao lưu và khôi phục

### 3.1. Qua giao diện

- **Xuất gói sao lưu (.tar.gz)**: gói metadata (bật "Kèm dump PostgreSQL" nếu muốn đầy đủ dữ liệu CSDL).
- **Gửi lên kênh Telegram**: bật toggle, chọn kênh hoặc nhập Channel ID → bấm **"Gửi lên kênh Telegram"** → theo dõi tiến trình (Đang đóng gói → Đang kiểm tra kênh → Đang tải lên kênh) → nhận kết quả Message ID, tên tệp, SHA-256. Khi bật kèm `postgres.dump`, quá trình có thể mất vài chục giây đến vài phút (chạy nền trên máy chủ, có thể tắt trình duyệt).
- **Khôi phục từ kênh**: chọn kênh cần quét → **"Tự tìm bản sao lưu mới nhất trên kênh"** → xem trước → **"Tải về & khôi phục từ kênh"** → xác nhận.
- **Khôi phục từ máy**: chọn tệp `.tar.gz` → xem trước → **Khôi phục** (bật "Khôi phục kèm DB dump" nếu gói có `postgres.dump`).
- Sau khôi phục: nếu thiếu quyền kênh hoặc phiên Telegram, dùng **"Đăng nhập lại Telegram (OTP)"** để làm mới phiên.

### 3.2. Sao lưu CSDL thủ công (khuyến nghị trước khi nâng cấp)

```sh
BK=/opt/teldrive-backup-$(date +%Y%m%d-%H%M)
mkdir -p "$BK"
docker exec postgres_db pg_dump -U teldrive -d postgres -Fc > "$BK/postgres.dump"
cp /opt/teldrive/docker-compose.yml /opt/teldrive/config.toml "$BK/"
```

Khôi phục CSDL:

```sh
docker stop teldrive
docker exec -i postgres_db pg_restore -U teldrive -d postgres --clean --if-exists --no-owner < "$BK/postgres.dump"
docker start teldrive
```

---

## 4. Kiểm tra nhanh sau khi cài / nâng cấp

```sh
docker ps --format "{{.Names}} {{.Status}}"
docker logs teldrive --tail 30
curl -s http://127.0.0.1:8081/api/auth/password/status
curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1:8081/
```

Trên giao diện: đăng nhập → mở My Drive → tải thử một tệp → vào **Cài đặt → Sao lưu** thử xuất gói → **Cài đặt → Tài khoản** kiểm tra bot/kênh.

---

## 5. Ghi chú vận hành

- Teldrive là lớp bọc quanh tài khoản Telegram; tuân thủ giới hạn API Telegram, nếu lạm dụng có thể bị giới hạn/khoá tài khoản.
- Nên đặt sau reverse proxy có HTTPS, không mở trực tiếp cổng HTTP ra Internet.
- Tài liệu gốc của dự án: https://teldrive-docs.pages.dev
- Người muốn tự build: repo có `Dockerfile` và workflow GitHub Actions (mỗi fork tự build image về GHCR của fork); tuy nhiên dùng image có sẵn là đủ.
