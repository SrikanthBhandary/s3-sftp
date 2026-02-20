# SFTP-S3 Server

A standalone SFTP server that provides SFTP access directly to S3-compatible storage (RustFS, MinIO, AWS S3, etc.).

## Architecture

```
FileZilla/sftp client (port 2222)
       ↓ SFTP
  SFTP-S3 Server
       ↓ S3 API
  RustFS S3 (port 9000)
```

This replaces the previous architecture that used FTP as an intermediary:
- ❌ Old: SFTP → FTP → S3 (had bugs with directory listings)
- ✅ New: SFTP → S3 (direct, clean, no FTP issues)

## Features

- **Direct S3 Access**: No FTP layer, talks directly to S3 API
- **S3-Compatible**: Works with RustFS, MinIO, AWS S3, or any S3-compatible storage
- **IAM Authentication**: Uses S3 access/secret keys as SFTP username/password
- **Full Directory Support**: Proper directory browsing without self-reference bugs
- **Folder Operations**: Upload/download entire folders

## Installation

```bash
go mod tidy
go build -o sftp-s3
chmod +x sftp-s3
```

## Usage

### Start Server

```bash
./sftp-s3 -s3 http://localhost:9000
```

Options:
- `-port 2222`: SFTP server port (default: 2222)
- `-s3 http://localhost:9000`: S3 endpoint URL

### Connect with FileZilla

1. Host: `sftp://localhost`
2. Port: `2222`
3. Protocol: `SFTP`
4. User: Your S3 access key (e.g., `rustfsadmin`)
5. Password: Your S3 secret key (e.g., `rustfs@dmin`)

### Connect with sftp Command Line

```bash
sftp -P 2222 rustfsadmin@localhost
# Enter password: rustfs@dmin
```

## How It Works

### Authentication
- SFTP username → S3 access key
- SFTP password → S3 secret key
- Credentials passed directly to S3 API

### File Operations
- **List**: S3 ListBuckets and ListObjectsV2 with delimiter="/"
- **Read**: S3 GetObject
- **Write**: S3 PutObject  
- **Delete**: S3 DeleteObject
- **Rename**: S3 CopyObject + DeleteObject

### Directory Handling
- Buckets appear as top-level folders
- S3 prefixes (common prefixes) appear as subdirectories
- No special directory objects created

## Advantages Over FTP Approach

1. **No Directory Listing Bugs**: Direct S3 API avoids FTP self-reference issues
2. **Simpler Architecture**: One less layer means fewer failure points
3. **Better Performance**: Direct S3 calls, no protocol translation overhead
4. **Easier Debugging**: All operations map 1:1 to S3 API calls
5. **More Reliable**: No libunftp MLSD errors or FTP protocol quirks

## Files

- `main.go` - SSH server setup and connection handling
- `s3fs.go` - S3 filesystem implementation (SFTP handlers)
- `keys.go` - RSA key generation for SSH host key
- `go.mod` - Dependencies

## Dependencies

- `github.com/pkg/sftp` - SFTP protocol implementation
- `golang.org/x/crypto/ssh` - SSH server
- `github.com/aws/aws-sdk-go-v2` - S3 API client

## Troubleshooting

### Connection refused
- Ensure server is running: `ps aux | grep sftp-s3`
- Check port: `lsof -i :2222`

### Authentication failed
- Verify S3 credentials are correct
- Test S3 directly: `aws s3 ls --endpoint-url http://localhost:9000`

### Files not visible
- Check S3 bucket exists: `aws s3 ls --endpoint-url http://localhost:9000`
- Verify RustFS is running: `curl http://localhost:9000`

## Why This Approach?

After attempting to use RustFS's built-in FTP server, we discovered critical bugs where directory listings returned self-references instead of actual contents. While fixes were implemented in RustFS source code, deployment issues prevented them from being used.

Rather than continuing to fight with:
1. FTP protocol limitations
2. Build/deployment complexity  
3. libunftp communication errors
4. Self-referencing directory bugs

We built this clean Go solution that:
- Bypasses FTP entirely
- Uses battle-tested S3 API
- Provides reliable SFTP access
- Works with any S3-compatible storage

## License

MIT
