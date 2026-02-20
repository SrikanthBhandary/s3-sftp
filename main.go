package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func main() {
	port := flag.Int("port", 2222, "SFTP server port")
	s3Endpoint := flag.String("s3", "http://localhost:9000", "S3 endpoint URL")
	flag.Parse()

	// Configure SSH server
	config := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			username := conn.User()
			log.Printf("Authentication attempt: user=%s", username)
			// Store credentials for S3 access
			return &ssh.Permissions{
				Extensions: map[string]string{
					"access_key":  username,
					"secret_key":  string(password),
					"s3_endpoint": *s3Endpoint,
				},
			}, nil
		},
	}

	// Generate host key
	privateKey, err := generateHostKey()
	if err != nil {
		log.Fatalf("Failed to generate host key: %v", err)
	}
	config.AddHostKey(privateKey)

	// Start SSH listener
	listener, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", *port))
	if err != nil {
		log.Fatalf("Failed to listen: %v", err)
	}
	defer listener.Close()

	log.Printf("SFTP server listening on port %d", *port)
	log.Printf("S3 backend: %s", *s3Endpoint)

	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Printf("Failed to accept connection: %v", err)
			continue
		}

		go handleConnection(conn, config)
	}
}

func handleConnection(netConn net.Conn, config *ssh.ServerConfig) {
	defer netConn.Close()

	// SSH handshake
	sshConn, chans, reqs, err := ssh.NewServerConn(netConn, config)
	if err != nil {
		log.Printf("SSH handshake failed: %v", err)
		return
	}
	defer sshConn.Close()

	// Get credentials from permissions
	perms := sshConn.Permissions
	accessKey := perms.Extensions["access_key"]
	secretKey := perms.Extensions["secret_key"]
	s3Endpoint := perms.Extensions["s3_endpoint"]

	log.Printf("User %s connected from %s", accessKey, sshConn.RemoteAddr())

	// Discard all global requests
	go ssh.DiscardRequests(reqs)

	// Handle channels
	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			newChannel.Reject(ssh.UnknownChannelType, "unknown channel type")
			continue
		}

		channel, requests, err := newChannel.Accept()
		if err != nil {
			log.Printf("Failed to accept channel: %v", err)
			continue
		}

		go func(in <-chan *ssh.Request) {
			for req := range in {
				ok := false
				if req.Type == "subsystem" && string(req.Payload[4:]) == "sftp" {
					ok = true
				}
				req.Reply(ok, nil)
			}
		}(requests)

		// Create S3 filesystem
		fs := NewS3FileSystem(s3Endpoint, accessKey, secretKey)

		// Start SFTP server
		server := sftp.NewRequestServer(channel, sftp.Handlers{
			FileGet:  fs,
			FilePut:  fs,
			FileCmd:  fs,
			FileList: fs,
		})

		if err := server.Serve(); err != nil && err != io.EOF {
			log.Printf("SFTP server error: %v", err)
		}

		log.Printf("User %s disconnected", accessKey)
	}
}

func generateHostKey() (ssh.Signer, error) {
	// Check if key exists
	keyPath := "host_key"
	if _, err := os.Stat(keyPath); err == nil {
		// Load existing key
		privateBytes, err := os.ReadFile(keyPath)
		if err != nil {
			return nil, err
		}
		return ssh.ParsePrivateKey(privateBytes)
	}

	// Generate new key
	privateKey, err := generateRSAKey(2048)
	if err != nil {
		return nil, err
	}

	// Save key
	if err := os.WriteFile(keyPath, privateKey, 0600); err != nil {
		return nil, err
	}

	return ssh.ParsePrivateKey(privateKey)
}
