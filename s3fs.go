package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/pkg/sftp"
)

type S3FileSystem struct {
	client    *s3.Client
	endpoint  string
	accessKey string
	secretKey string
}

func NewS3FileSystem(endpoint, accessKey, secretKey string) *S3FileSystem {
	// Create S3 client
	cfg, _ := config.LoadDefaultConfig(context.TODO(),
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")),
	)

	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})

	return &S3FileSystem{
		client:    client,
		endpoint:  endpoint,
		accessKey: accessKey,
		secretKey: secretKey,
	}
}

// Fileread handles file read requests
func (fs *S3FileSystem) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	log.Printf("[READ] %s", r.Filepath)

	bucket, key := fs.parsePath(r.Filepath)
	if key == "" {
		return nil, fmt.Errorf("cannot read bucket root")
	}

	// Get object from S3
	output, err := fs.client.GetObject(context.TODO(), &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		log.Printf("[READ] Failed: %v", err)
		return nil, err
	}
	defer output.Body.Close()

	// Read entire object into memory
	data, err := io.ReadAll(output.Body)
	if err != nil {
		return nil, err
	}

	return &bytesReaderAt{data: data}, nil
}

// Filewrite handles file write requests
func (fs *S3FileSystem) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	log.Printf("[WRITE] %s", r.Filepath)

	bucket, key := fs.parsePath(r.Filepath)
	if key == "" {
		return nil, fmt.Errorf("cannot write to bucket root")
	}

	return &s3WriterAt{
		fs:     fs,
		bucket: bucket,
		key:    key,
		data:   make([]byte, 0),
	}, nil
}

// Filecmd handles file commands
func (fs *S3FileSystem) Filecmd(r *sftp.Request) error {
	log.Printf("[CMD] %s %s", r.Method, r.Filepath)

	bucket, key := fs.parsePath(r.Filepath)

	switch r.Method {
	case "Remove":
		if key == "" {
			return fmt.Errorf("cannot remove bucket via SFTP")
		}
		_, err := fs.client.DeleteObject(context.TODO(), &s3.DeleteObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String(key),
		})
		return err

	case "Rename":
		srcBucket, srcKey := fs.parsePath(r.Filepath)
		dstBucket, dstKey := fs.parsePath(r.Target)

		// Check if source is a directory by trying to list with it as prefix
		srcPrefix := srcKey
		if !strings.HasSuffix(srcPrefix, "/") {
			srcPrefix += "/"
		}

		listOutput, err := fs.client.ListObjectsV2(context.TODO(), &s3.ListObjectsV2Input{
			Bucket:  aws.String(srcBucket),
			Prefix:  aws.String(srcPrefix),
			MaxKeys: aws.Int32(1),
		})

		isDirectory := err == nil && listOutput.KeyCount != nil && *listOutput.KeyCount > 0

		if isDirectory {
			// Rename directory - copy all objects with this prefix
			return fs.renameDirectory(srcBucket, srcKey, dstBucket, dstKey)
		}

		// Rename single file
		// Copy object
		_, err = fs.client.CopyObject(context.TODO(), &s3.CopyObjectInput{
			Bucket:     aws.String(dstBucket),
			Key:        aws.String(dstKey),
			CopySource: aws.String(fmt.Sprintf("%s/%s", srcBucket, srcKey)),
		})
		if err != nil {
			return err
		}

		// Delete source
		_, err = fs.client.DeleteObject(context.TODO(), &s3.DeleteObjectInput{
			Bucket: aws.String(srcBucket),
			Key:    aws.String(srcKey),
		})
		return err

	case "Mkdir":
		// S3 doesn't have real directories - they're virtual
		// Just return success
		return nil

	case "Rmdir":
		// Can't remove directories in S3
		return nil

	case "Setstat", "SetStat":
		// Ignore - S3 doesn't support setting stats
		return nil

	default:
		return fmt.Errorf("unsupported method: %s", r.Method)
	}
}

// Filelist handles directory listing
func (fs *S3FileSystem) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	log.Printf("[LIST] %s", r.Filepath)

	if r.Filepath == "/" || r.Filepath == "" {
		// List buckets
		return fs.listBuckets()
	}

	bucket, prefix := fs.parsePath(r.Filepath)

	// List objects in bucket with prefix
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	output, err := fs.client.ListObjectsV2(context.TODO(), &s3.ListObjectsV2Input{
		Bucket:    aws.String(bucket),
		Prefix:    aws.String(prefix),
		Delimiter: aws.String("/"),
	})
	if err != nil {
		log.Printf("[LIST] Failed: %v", err)
		return nil, err
	}

	var fileInfos []os.FileInfo

	// Add directories (common prefixes)
	for _, cp := range output.CommonPrefixes {
		if cp.Prefix == nil {
			continue
		}
		dirName := strings.TrimPrefix(*cp.Prefix, prefix)
		dirName = strings.TrimSuffix(dirName, "/")
		if dirName == "" {
			continue
		}

		fileInfos = append(fileInfos, &s3FileInfo{
			name:  dirName,
			size:  0,
			mode:  os.ModeDir | 0755,
			mtime: time.Now(),
			isDir: true,
		})
	}

	// Add files
	for _, obj := range output.Contents {
		if obj.Key == nil {
			continue
		}
		fileName := strings.TrimPrefix(*obj.Key, prefix)
		if fileName == "" || strings.HasSuffix(fileName, "/") {
			continue
		}

		size := int64(0)
		if obj.Size != nil {
			size = *obj.Size
		}

		mtime := time.Now()
		if obj.LastModified != nil {
			mtime = *obj.LastModified
		}

		fileInfos = append(fileInfos, &s3FileInfo{
			name:  fileName,
			size:  size,
			mode:  0644,
			mtime: mtime,
			isDir: false,
		})
	}

	log.Printf("[LIST] Returning %d entries", len(fileInfos))
	return &listerAt{fileInfos: fileInfos}, nil
}

func (fs *S3FileSystem) listBuckets() (sftp.ListerAt, error) {
	output, err := fs.client.ListBuckets(context.TODO(), &s3.ListBucketsInput{})
	if err != nil {
		return nil, err
	}

	var fileInfos []os.FileInfo
	for _, bucket := range output.Buckets {
		if bucket.Name == nil {
			continue
		}

		mtime := time.Now()
		if bucket.CreationDate != nil {
			mtime = *bucket.CreationDate
		}

		fileInfos = append(fileInfos, &s3FileInfo{
			name:  *bucket.Name,
			size:  0,
			mode:  os.ModeDir | 0755,
			mtime: mtime,
			isDir: true,
		})
	}

	return &listerAt{fileInfos: fileInfos}, nil
}

func (fs *S3FileSystem) parsePath(p string) (bucket, key string) {
	p = strings.TrimPrefix(p, "/")
	parts := strings.SplitN(p, "/", 2)

	bucket = parts[0]
	if len(parts) > 1 {
		key = parts[1]
	}
	return
}

// Helper types
type bytesReaderAt struct {
	data []byte
}

func (b *bytesReaderAt) ReadAt(p []byte, off int64) (n int, err error) {
	if off >= int64(len(b.data)) {
		return 0, io.EOF
	}
	n = copy(p, b.data[off:])
	if n < len(p) {
		err = io.EOF
	}
	return
}

type s3WriterAt struct {
	fs     *S3FileSystem
	bucket string
	key    string
	data   []byte
}

func (w *s3WriterAt) WriteAt(p []byte, off int64) (n int, err error) {
	// Expand buffer if needed
	minLen := int(off) + len(p)
	if minLen > len(w.data) {
		newData := make([]byte, minLen)
		copy(newData, w.data)
		w.data = newData
	}

	return copy(w.data[off:], p), nil
}

func (w *s3WriterAt) Close() error {
	log.Printf("[UPLOAD] %s/%s (%d bytes)", w.bucket, w.key, len(w.data))

	_, err := w.fs.client.PutObject(context.TODO(), &s3.PutObjectInput{
		Bucket: aws.String(w.bucket),
		Key:    aws.String(w.key),
		Body:   strings.NewReader(string(w.data)),
	})
	return err
}

type listerAt struct {
	fileInfos []os.FileInfo
}

func (l *listerAt) ListAt(ls []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l.fileInfos)) {
		return 0, io.EOF
	}
	n := copy(ls, l.fileInfos[offset:])
	if n < len(ls) {
		return n, io.EOF
	}
	return n, nil
}

type s3FileInfo struct {
	name  string
	size  int64
	mode  fs.FileMode
	mtime time.Time
	isDir bool
}

func (fi *s3FileInfo) Name() string       { return fi.name }
func (fi *s3FileInfo) Size() int64        { return fi.size }
func (fi *s3FileInfo) Mode() fs.FileMode  { return fi.mode }
func (fi *s3FileInfo) ModTime() time.Time { return fi.mtime }
func (fi *s3FileInfo) IsDir() bool        { return fi.isDir }
func (fi *s3FileInfo) Sys() interface{}   { return nil }

// renameDirectory copies all objects from source prefix to destination prefix
func (fs *S3FileSystem) renameDirectory(srcBucket, srcKey, dstBucket, dstKey string) error {
	srcPrefix := srcKey
	if !strings.HasSuffix(srcPrefix, "/") {
		srcPrefix += "/"
	}
	dstPrefix := dstKey
	if !strings.HasSuffix(dstPrefix, "/") {
		dstPrefix += "/"
	}

	log.Printf("[RENAME DIR] %s/%s -> %s/%s", srcBucket, srcPrefix, dstBucket, dstPrefix)

	// List all objects with source prefix
	var continuationToken *string
	var objectsToDelete []string

	for {
		listOutput, err := fs.client.ListObjectsV2(context.TODO(), &s3.ListObjectsV2Input{
			Bucket:            aws.String(srcBucket),
			Prefix:            aws.String(srcPrefix),
			ContinuationToken: continuationToken,
		})
		if err != nil {
			return fmt.Errorf("failed to list objects: %w", err)
		}

		// Copy each object to new location
		for _, obj := range listOutput.Contents {
			if obj.Key == nil {
				continue
			}

			srcObjKey := *obj.Key
			// Replace prefix
			dstObjKey := strings.Replace(srcObjKey, srcPrefix, dstPrefix, 1)

			log.Printf("[COPY] %s -> %s", srcObjKey, dstObjKey)

			// Copy object
			_, err := fs.client.CopyObject(context.TODO(), &s3.CopyObjectInput{
				Bucket:     aws.String(dstBucket),
				Key:        aws.String(dstObjKey),
				CopySource: aws.String(fmt.Sprintf("%s/%s", srcBucket, srcObjKey)),
			})
			if err != nil {
				return fmt.Errorf("failed to copy %s: %w", srcObjKey, err)
			}

			objectsToDelete = append(objectsToDelete, srcObjKey)
		}

		// Check if more pages
		if listOutput.IsTruncated == nil || !*listOutput.IsTruncated {
			break
		}
		continuationToken = listOutput.NextContinuationToken
	}

	// Delete all source objects
	for _, key := range objectsToDelete {
		log.Printf("[DELETE] %s", key)
		_, err := fs.client.DeleteObject(context.TODO(), &s3.DeleteObjectInput{
			Bucket: aws.String(srcBucket),
			Key:    aws.String(key),
		})
		if err != nil {
			log.Printf("[WARN] Failed to delete %s: %v", key, err)
		}
	}

	log.Printf("[RENAME DIR] Completed: moved %d objects", len(objectsToDelete))
	return nil
}
