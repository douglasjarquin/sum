package release

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var reproducibleTime = time.Unix(0, 0).UTC()

func createTarGz(parent, rootName, destination string) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(destination), ".archive-")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	gzipWriter, err := gzip.NewWriterLevel(temp, gzip.BestSpeed)
	if err != nil {
		return err
	}
	gzipWriter.Header.ModTime = reproducibleTime
	tarWriter := tar.NewWriter(gzipWriter)
	root := filepath.Join(parent, rootName)
	walkErr := filepath.WalkDir(root, func(path string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(parent, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		header := &tar.Header{Name: name, ModTime: reproducibleTime, AccessTime: reproducibleTime, ChangeTime: reproducibleTime, Uid: 0, Gid: 0, Uname: "", Gname: "", Format: tar.FormatPAX}
		switch {
		case item.IsDir():
			header.Typeflag = tar.TypeDir
			header.Mode = 0755
			return tarWriter.WriteHeader(header)
		case info.Mode().IsRegular():
			header.Typeflag = tar.TypeReg
			header.Mode = int64(info.Mode().Perm())
			header.Size = info.Size()
			if err = tarWriter.WriteHeader(header); err != nil {
				return err
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tarWriter, file)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		default:
			return fmt.Errorf("archive entry %s is not a regular file or directory", name)
		}
	})
	if walkErr == nil {
		walkErr = tarWriter.Close()
	} else {
		_ = tarWriter.Close()
	}
	if walkErr == nil {
		walkErr = gzipWriter.Close()
	} else {
		_ = gzipWriter.Close()
	}
	if walkErr == nil {
		walkErr = temp.Close()
	} else {
		_ = temp.Close()
	}
	if walkErr != nil {
		return walkErr
	}
	if err = os.Chmod(tempName, 0644); err != nil {
		return err
	}
	return os.Rename(tempName, destination)
}

func verifyTarGz(archivePath, rootName, payload string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer gzipReader.Close()
	tarReader := tar.NewReader(gzipReader)
	seen := map[string]bool{}
	files := 0
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(header.Name, "/")
		if name != rootName && !strings.HasPrefix(name, rootName+"/") {
			return fmt.Errorf("archive entry %s escapes package root", header.Name)
		}
		if seen[name] {
			return fmt.Errorf("archive entry %s is duplicated", name)
		}
		seen[name] = true
		switch header.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
			rel := strings.TrimPrefix(name, rootName+"/")
			source := filepath.Join(payload, filepath.FromSlash(rel))
			wantSHA, wantSize, err := hashFile(source)
			if err != nil {
				return fmt.Errorf("archive file %s has no payload counterpart: %w", rel, err)
			}
			hash := sha256.New()
			size, err := io.Copy(hash, tarReader)
			if err != nil {
				return err
			}
			if size != wantSize || hex.EncodeToString(hash.Sum(nil)) != wantSHA {
				return fmt.Errorf("archive file %s does not match its payload", rel)
			}
			files++
		default:
			return fmt.Errorf("archive entry %s has unsupported type %d", header.Name, header.Typeflag)
		}
	}
	payloadFiles := 0
	if err = filepath.WalkDir(payload, func(_ string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !item.IsDir() {
			payloadFiles++
		}
		return nil
	}); err != nil {
		return err
	}
	if files != payloadFiles {
		return fmt.Errorf("archive file count %d does not match payload file count %d", files, payloadFiles)
	}
	return nil
}
