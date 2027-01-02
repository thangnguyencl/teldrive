# Teldrive

Teldrive là công cụ tự lưu trữ giúp quản lý tệp trên Telegram thông qua tài khoản Telegram của bạn: tải lên, tải xuống, phát trực tiếp, chia sẻ tệp và quản lý theo thư mục — kèm giao diện web và hỗ trợ Rclone.

Bản fork này bổ sung đăng nhập bằng tài khoản/mật khẩu, giao diện tiếng Việt, sao lưu/khôi phục dữ liệu và các cải tiến tải tệp.

---

## 1. Tính năng bổ sung trong bản fork

### 1.1. Đăng nhập bằng tên người dùng / mật khẩu

- Tùy chọn cấu hình `jwt.password-auth` (mặc định `false` để tương thích ngược).
- Khi bật `password-auth = true`:
  - **Lần đầu tiên (chưa có người dùng)**: giao diện hiển thị trình hướng dẫn tạo tài khoản quản trị (tên đăng nhập, tên hiển thị, mật khẩu ≥ 8 ký tự), sau đó xác thực Telegram **một lần** bằng QR hoặc mã OTP. Sau khi xác thực, máy chủ tạo tài khoản với mật khẩu đã băm (bcrypt) và lưu phiên Telegram cho các lần sau.
  - **Các lần sau**: chỉ cần đăng nhập bằng tên người dùng và mật khẩu, không cần Telegram.
  - Điểm cuối: `POST /api/auth/password/login`, `POST /api/auth/password/bootstrap`, `GET /api/auth/password/status`.
  - Khi bật chế độ này, `POST /api/auth/login` kiểu cũ bị từ chối với mã `409`.
- Bảng `users` có thêm cột `password_hash`, `password_changed_at` và ràng buộc duy nhất theo `lower(user_name)` (migration `20260405120000_password_auth.sql`).

### 1.2. Giao diện tiếng Việt

- Toàn bộ chuỗi hiển thị được dịch tập trung trong `src/i18n/vi.ts` và `src/i18n/file-browser.ts` của repo giao diện.
- Docker image được build tự động qua GitHub Actions: luôn lấy bản `main` mới nhất của repo giao diện, chạy `pnpm install` + `vite build` rồi chép `dist` vào `ui/dist` trước khi build binary Go.
- Hỗ trợ chuyển giao diện theo ngôn ngữ của trình duyệt.

### 1.3. Sao lưu và khôi phục dữ liệu (`.tar.gz`)

- Trang **Cài đặt → Sao lưu**:
  - **Xuất gói sao lưu**: gồm `manifest.json` (`schema_version`, `exported_at`, `channel_ids`, phiên bản ứng dụng), `metadata.json` (cây thư mục, danh sách tệp, parts/message_id + salt, kênh, tổng dung lượng — **không** chứa `password_hash`), `CONFIG_README.txt` (ghi chú nội dung gói và các cấu hình cần khớp; mặc định ẩn giá trị nhạy cảm).
  - **Tùy chọn "Kèm dump PostgreSQL"** (`include_db_dump = true`): thêm tệp `postgres.dump` (SQL dump đầy đủ do `pg_dump` tạo) vào gói — chứa mọi bảng/cột (kể cả `users.password_hash`, `files.topic_id`, `scan_tasks`, `channels`, `uploads`, `bots`, `kv`, `file_shares`, `events`).
  - **Xem trước và khôi phục**: kiểm tra tương thích `schema_version`, gán lại `user_id` theo quản trị viên đang đăng nhập, nhập thư mục cha trước con trong **một giao dịch cơ sở dữ liệu**, báo cáo số thư mục/tệp cùng danh sách `channel_id` cần quyền truy cập Telegram, cảnh báo nếu thiếu quyền kênh hoặc thiếu phiên Telegram.
  - **Khôi phục kèm DB dump**: nếu gói có `postgres.dump`, có thể chọn nạp lại toàn bộ CSDL bằng `psql` (tùy chọn `X-Restore-DB: 1` trong yêu cầu import) trước khi áp metadata.
  - **Sao lưu lên kênh Telegram** (`POST /api/backup/channel/send`): bật toggle "Gửi bản sao lưu lên kênh Telegram", chọn kênh trong danh sách **Tài khoản** (hoặc nhập Channel ID riêng). Máy chủ đóng gói rồi upload **trực tiếp bằng phiên MTProto (user session)** của tài khoản đang đăng nhập — không giới hạn 50 MB của Bot API, không upload qua trình duyệt/Cloudflare.
    - Tên tệp chuẩn hoá: `teldrive-backup_<YYYYMMDD-HHMMSS>_<meta|pgdump>.tar.gz`.
    - Caption chứa `version`, `created` (UTC), `has_postgres_dump`, `size_bytes`, `sha256`.
    - Kết quả trả về: kênh (id/tên), `message_id`, tên tệp, dung lượng, `sha256`, caption.
  - **Tự tìm bản sao lưu mới nhất trên kênh** (`GET /api/backup/channel/latest?channelId=...`): quét lịch sử kênh (100 message gần nhất), lọc tệp có tiền tố `teldrive-backup_`, tải về kiểm tra `sha256` (đối chiếu caption) + `manifest.json`, chọn bản hợp lệ mới nhất; trả về tên tệp, thời gian tạo, dung lượng, có `postgres.dump` hay không, `sha256`, `message_id`.
  - **Khôi phục từ kênh** (`POST /api/backup/channel/restore`): tải bản sao lưu từ kênh (bản mới nhất hoặc `messageId` chỉ định), kiểm tra `sha256`, chạy cùng luồng xem trước/khôi phục (tùy chọn `restore_db_dump`).
  - **Cảnh báo bảo mật**: khi gửi kèm `postgres.dump`, gói chứa `password_hash`, session/bot token, `kv`, `events`... — chỉ gửi vào **kênh riêng tư** do bạn quản trị. Gửi lên kênh **từ chối** `include_secrets = true` (không bao giờ đưa `jwt.secret`/`encryption-key` lên Telegram).
- Điểm cuối: `POST /api/backup/export`, `POST /api/backup/preview`, `POST /api/backup/import`, `POST /api/backup/channel/send`, `GET /api/backup/channel/latest`, `POST /api/backup/channel/restore`.

### 1.4. Kết nối lại / đăng nhập lại Telegram bằng OTP

- Dành cho người dùng đã đăng nhập bằng mật khẩu, dùng khi phiên Telegram hết hạn hoặc sau khi khôi phục dữ liệu sang máy chủ mới.
- Điểm cuối (yêu cầu session web hợp lệ): `POST /api/auth/telegram/attempts`, `GET/DELETE /api/auth/telegram/attempts/{id}`, `POST .../phone/send-code`, `POST .../phone/sign-in`, `POST .../password` (hỗ trợ tài khoản có 2FA Telegram).
- Sau khi xác thực OTP thành công, `tg_session` của đúng người dùng hiện tại được cập nhật; `password_hash` và dữ liệu tệp/kênh giữ nguyên.
- Giao diện: nút **"Đăng nhập lại Telegram (OTP)"** tại **Cài đặt → Tài khoản** và **"Kết nối lại Telegram (OTP)"** tại **Cài đặt → Sao lưu**.

### 1.5. Sửa luồng tải / phát tệp

- Giao diện dùng `/api/files/{id}/content` và `/api/shares/{id}/files/{fileId}/content` (đúng endpoint của máy chủ), xác thực bằng cookie `access_token`/`share_token`.
- File tải về có tên `teldrive-backup-YYYYMMDD-HHMMSS.tar.gz` và không bị trình duyệt di động tự giải nén/đổi tên sai.

### 1.6. Đồng bộ migration

- Bổ sung đầy đủ các migration còn thiếu (`20260305120000_auth_sessions_v2`, `20260307170000_api_keys`, `20260313110000_periodic_jobs`, `20260326125500_files_upsert_conflict_target`, `20260405120000_password_auth`, ...).
- **Lưu ý**: migration `auth_sessions_v2` sẽ `TRUNCATE bảng sessions` — nếu bản cài cũ chưa chạy migration này, các phiên Telegram đã lưu sẽ bị xoá và cần đăng nhập Telegram lại một lần. Hãy sao lưu CSDL trước khi nâng cấp.
- Sửa lỗi truy vấn danh sách bot (Jet alias) để `GET /api/users/config` trả về đủ bot sau khi thêm.

---

## 2. Cài đặt trên Linux / Ubuntu

### 2.1. Yêu cầu

- Ubuntu 20.04 trở lên (hoặc distro Linux có Docker Engine).
- Docker Engine + Docker Compose plugin.
- PostgreSQL có extension `pgroonga` (dùng image `groonga/pgroonga:latest-alpine-17`).
- Một tài khoản Telegram (đăng nhập một lần để tạo quyền truy cập).

Cài Docker trên Ubuntu:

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

### 2.2. Dùng Docker image có sẵn (khuyến nghị)

Image được GitHub Actions build và đẩy lên GHCR: **`ghcr.io/thangnguyencl/teldrive:latest`** (kèm tag `main`, `sha-<commit>`).

Tạo thư mục làm việc và `docker-compose.yml`:

```sh
sudo mkdir -p /opt/teldrive && cd /opt/teldrive
```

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

Tạo mạng và volume dùng chung, sau đó khởi động:

```sh
docker network create postgres
docker volume create postgres_data
```

### 2.3. Cấu hình `config.toml`

```toml
[db]
data-source = "postgres://teldrive:change-me@postgres_db/postgres?sslmode=disable"

[jwt]
password-auth = true
allowed-users = []              # danh sách username Telegram được phép; để trống = cho phép tất cả
secret = "<chuỗi bí mật ngẫu nhiên, ví dụ: openssl rand -hex 32>"
session-time = "30d"

[tg.uploads]
encryption-key = "<khóa mã hóa tệp, giữ nguyên khi nâng cấp>"

[tg]
app-id = <Telegram API ID>
app-hash = "<Telegram API Hash>"
```

- Lấy `app-id`/`app-hash` tại https://my.telegram.org → API development tools.
- Có thể đặt cấu hình bằng biến môi trường: `TELDRIVE_JWT_PASSWORD_AUTH=true`, `TELDRIVE_JWT_SECRET=...`, `TELDRIVE_DB_DATA_SOURCE=...`, `TELDRIVE_TG_UPLOADS_ENCRYPTION_KEY=...`.
- **Giữ nguyên** `jwt.secret`, `tg.uploads.encryption-key`, `tg.app-id`/`app-hash` và dữ liệu CSDL khi nâng cấp để không mất dữ liệu hoặc phải đăng nhập lại.
- Không mở `8080` ra ngoài nếu không cần; có thể đặt sau reverse proxy (Nginx/Caddy) trên cổng riêng.

Khởi động và cập nhật:

```sh
docker compose up -d
docker compose ps
docker logs -f teldrive
```

Cập nhật lên bản mới (chỉ lại container teldrive):

```sh
docker compose pull teldrive
docker compose up -d --no-deps teldrive
```

Nếu GHCR yêu cầu đăng nhập:

```sh
echo <GH_TOKEN> | docker login ghcr.io -u <github-user> --password-stdin
```

> Không cần tự biên dịch Go trên server: dùng image build sẵn qua GitHub Actions để tránh tốn RAM/CPU và tránh lỗi build.

### 2.4. Tự build (tùy chọn)

Repo có `Dockerfile` (build binary Go + UI đã được chép sẵn vào `ui/dist`):

```sh
# tùy chọn: lấy UI mới nhất
git clone https://github.com/thangnguyencl/teldrive-ui
cd teldrive-ui && pnpm install && pnpm run build && cd ..
cp -r teldrive-ui/dist ui/dist

docker build -t teldrive:local .
```

### 2.5. Tạo tài khoản quản trị lần đầu

1. Mở giao diện web (ví dụ `http://<địa-chỉ-server>:8081`).
2. Nhập **tên đăng nhập**, **tên hiển thị**, **mật khẩu** (≥ 8 ký tự).
3. Chọn **QR** (quét bằng Telegram) hoặc **Phone** → nhận mã OTP → nhập → hoàn tất.
4. Đăng nhập lại bằng tên người dùng + mật khẩu ở các lần sau.

### 2.6. Xử lý tài khoản cũ chưa có `password_hash`

Sau nâng cấp, tài khoản cũ có thể chưa có mật khẩu. Cách nhanh: đặt `password_hash` bằng bcrypt cost 12.

```sh
PASS='MatKhauTam123'
HASH=$(python3 -c "import crypt,sys; print(crypt.crypt(sys.argv[1], crypt.mksalt(crypt.METHOD_BLOWFISH, rounds=4096)))" "$PASS")
echo "$HASH"   # dạng $2b$12$...

docker exec postgres_db psql -U teldrive -d postgres -v h="$HASH" \
  -c "UPDATE teldrive.users SET password_hash = :'h', password_changed_at = timezone('utc'::text, now()), updated_at = timezone('utc'::text, now()) WHERE user_name = 'ten_dang_nhap';"
```

> Để đăng nhập bằng mật khẩu thành công, CSDL cần có ít nhất một phiên Telegram trong bảng `sessions`. Nếu bảng trống (ví dụ sau migration `auth_sessions_v2`), hãy đăng nhập Telegram một lần bằng giao diện khi `password-auth = false`, hoặc dùng chức năng **"Đăng nhập lại Telegram (OTP)"** trong Cài đặt sau khi đã có mật khẩu.

### 2.7. Kiểm tra sau cài đặt / nâng cấp

```sh
docker ps --format "{{.Names}} {{.Status}}"
docker logs teldrive --tail 30
curl -s http://127.0.0.1:8081/api/auth/password/status
curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1:8081/

docker exec postgres_db psql -U teldrive -d postgres -tAc \
  "SELECT (SELECT count(*) FROM teldrive.files) AS files, (SELECT count(*) FROM teldrive.users) AS users, (SELECT count(*) FROM teldrive.sessions) AS sessions, (SELECT count(*) FROM teldrive.bots) AS bots;"
```

Trên giao diện: đăng nhập → My Drive hiển thị danh sách tệp → tải thử một tệp → **Cài đặt → Sao lưu** thử xuất gói `.tar.gz` → **Cài đặt → Tài khoản** kiểm tra bot/kênh.

---

## 3. Sao lưu và khôi phục

### 3.1. Qua giao diện

- **Cài đặt → Sao lưu → "Xuất gói sao lưu (.tar.gz)"**: gói metadata (`manifest.json`, `metadata.json`, `CONFIG_README.txt`).
- Bật **"Kèm dump cơ sở dữ liệu PostgreSQL (postgres.dump)"** nếu muốn gói có đầy đủ dữ liệu các bảng (kể cả `password_hash`, `topic_id`, `scan_tasks`). Dung lượng gói sẽ lớn hơn và việc xuất mất thêm vài giây (chạy `pg_dump`).
- Khi khôi phục: tải gói lên, xem trước, bấm **Khôi phục**; nếu gói có `postgres.dump` có thể bật **"Khôi phục kèm DB dump (ghi đè CSDL hiện tại)"**.
- **Sao lưu lên kênh Telegram**: bật **"Gửi bản sao lưu lên kênh Telegram"**, chọn kênh (lấy từ tab **Tài khoản**) hoặc nhập Channel ID riêng rồi bấm **"Gửi lên kênh Telegram"**. Gói được upload từ máy chủ bằng phiên Telegram (MTProto) và kết quả hiển thị kênh, Message ID, tên tệp, dung lượng, SHA-256.
- **Khôi phục mới nhất từ kênh**: trong mục Khôi phục, chọn kênh cần quét, bấm **"Tự tìm bản sao lưu mới nhất trên kênh"**; xem trước tên tệp, thời gian, dung lượng, có `postgres.dump`, SHA-256; bấm **"Tải về & khôi phục từ kênh"** và xác nhận.
- **Bảo mật**: gói kèm `postgres.dump` chứa dữ liệu nhạy cảm (`password_hash`, token bot/session, `kv`...). Chỉ gửi vào **kênh riêng tư** mà chỉ bạn quản trị; cân nhắc bật quyền giới hạn thành viên của kênh. Không bao giờ gửi kèm `jwt.secret` hoặc `encryption-key` lên Telegram (`include_secrets` bị từ chối ở endpoint gửi kênh).
- Tệp được tham chiếu theo `channel_id` + message id trên Telegram → bản cài đích cần tài khoản Telegram có quyền truy cập các kênh đã liệt kê.
- Lưu ý phiên bản client: `pg_dump`/`psql` trong image (`postgresql17-client` trên `alpine:3.22`) cần cùng hoặc mới hơn bản chính của PostgreSQL server.

### 3.2. Sao lưu toàn bộ cơ sở dữ liệu (khuyến nghị trước khi nâng cấp)

```sh
BK=/opt/teldrive-backup-$(date +%Y%m%d-%H%M)
mkdir -p "$BK"
docker exec postgres_db pg_dump -U teldrive -d postgres -Fc > "$BK/postgres.dump"
docker exec postgres_db pg_dump -U teldrive -d postgres --inserts > "$BK/postgres-inserts.sql"
cp /opt/teldrive/docker-compose.yml /opt/teldrive/config.toml "$BK/"
ls -la "$BK"
```

Kiểm tra bản dump: `docker exec -i postgres_db pg_restore -l < "$BK/postgres.dump" | head`.

Khôi phục:

```sh
docker stop teldrive
docker exec -i postgres_db pg_restore -U teldrive -d postgres --clean --if-exists --no-owner < "$BK/postgres.dump"
docker start teldrive
docker logs teldrive --tail 30
```

### 3.3. Lưu ý khi chuyển sang bản cài mới

- Gói `.tar.gz` chỉ chứa metadata + tham chiếu Telegram; dữ liệu tệp thật nằm trên Telegram.
- Sau khi khôi phục, nếu thiếu quyền kênh hoặc phiên Telegram, dùng **"Đăng nhập lại Telegram (OTP)"** để làm mới phiên.
- Nếu gói xuất không kèm bí mật, cần cấu hình lại `tg.uploads.encryption-key` trên bản cài đích để giải mã tệp đã mã hóa.

---

## 4. Rollback nhanh

```sh
BK=/opt/teldrive-backup-YYYYMMDD-HHMM

# 1) Trả cấu hình và compose về bản cũ (nếu đã đổi)
cp "$BK/docker-compose.yml" /opt/teldrive/docker-compose.yml
cp "$BK/config.toml" /opt/teldrive/config.toml

# 2) Khôi phục CSDL về trạng thái trước nâng cấp
docker stop teldrive
docker exec -i postgres_db pg_restore -U teldrive -d postgres --clean --if-exists --no-owner < "$BK/postgres.dump"

# 3) Chạy lại container với image/cấu hình cũ
cd /opt/teldrive
docker compose up -d --no-deps teldrive
docker logs teldrive --tail 30
```

---

## 5. Ghi chú vận hành

- Teldrive là lớp bọc quanh tài khoản Telegram; tuân thủ giới hạn API của Telegram, nếu lạm dụng có thể bị giới hạn/khoá tài khoản.
- Nên đặt Teldrive sau reverse proxy (Nginx/Caddy/Cloudflare Tunnel) có HTTPS thay vì mở cổng HTTP ra Internet.
- Không dùng chung cổng `80`/`443` với các dịch vụ khác nếu không có reverse proxy phân luồng theo tên miền.
- Tài liệu gốc của dự án: https://teldrive-docs.pages.dev
