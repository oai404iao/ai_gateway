package journal

import (
	"errors"
	"io"
	"os"
	"syscall"

	"github.com/google/uuid"
)

var ErrDatabase = errors.New("request journal database identity mismatch or not bound")

func validDatabase(id string) bool {
	value, err := uuid.Parse(id)
	return err == nil && value != uuid.Nil && value.String() == id
}

func (j *Journal) readIdentity() (string, error) {
	fd, err := syscall.Openat(int(j.dir.Fd()), ".identity", syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), ".identity")
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	st := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 || info.Size() != 36 {
		return "", ErrDatabase
	}
	var b [36]byte
	if _, err = io.ReadFull(f, b[:]); err != nil {
		return "", err
	}
	if !validDatabase(string(b[:])) {
		return "", ErrDatabase
	}
	return string(b[:]), nil
}

// BindDatabase must precede any writes or replay when the journal has an identity.
// An unmarked backlog cannot safely be attributed to a database retroactively.
func (j *Journal) BindDatabase(id string) error {
	if !validDatabase(id) {
		return ErrDatabase
	}
	j.life.Lock()
	defer j.life.Unlock()
	if j.dir == nil {
		return os.ErrClosed
	}
	if j.identity != "" {
		if id != j.identity {
			return ErrDatabase
		}
		j.bound = true
		return nil
	}
	if len(j.slots) != 0 || j.fault != nil {
		return ErrDatabase
	}
	dir := int(j.dir.Fd())
	fd, err := syscall.Openat(dir, ".identity", syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), ".identity")
	defer f.Close()
	if _, err = f.WriteString(id); err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = j.dir.Sync()
	}
	if err != nil {
		j.fault = err
		return err
	}
	j.identity = id
	j.bound = true
	return nil
}
