package cacheauth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	rootName    = "NativeLauncherCacheV1"
	adminName   = "NativeLauncherCacheAdminV1"
	manualEntry = "CacheManual.exe"
	provisioner = "CacheProvisionV1.exe"
	deployer    = "CacheDeployV2.exe"
	oldDeployer = "CacheDeploy.exe"
	helperName  = "CacheCleanup.exe"
	guardName   = "model.guard"
	recordName  = "deployment.json"
	ownerInfo   = windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION
	// No inheritable ACEs: every protected object gets its own descriptor.
	baseACL      = "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"
	directoryACL = baseACL + "(A;;0x1200a9;;;AU)"
	readACL      = baseACL + "(A;;0x120089;;;AU)"
	executeACL   = baseACL + "(A;;0x1200a9;;;AU)"
)

var (
	ErrUnavailable = errors.New("protected cache authorization is unavailable")
	accountSID     = regexp.MustCompile(`^S-1-(5-21-[0-9]+-[0-9]+-[0-9]+-[0-9]+|12-1-[0-9]+-[0-9]+-[0-9]+-[0-9]+)$`)
)

func ValidUser(sid string) bool {
	if !accountSID.MatchString(sid) {
		return false
	}
	s, err := windows.StringToSid(sid)
	return err == nil && s.String() == sid
}

func CurrentSID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

func digest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

type access struct {
	sid        string
	mask       uint32
	flags, typ uint8
}

func descriptor(sd *windows.SECURITY_DESCRIPTOR) (string, bool, []access, error) {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return "", false, nil, errors.New("missing security owner")
	}
	return aclEntries(sd, owner.String())
}

func aclEntries(sd *windows.SECURITY_DESCRIPTOR, owner string) (string, bool, []access, error) {
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return "", false, nil, errors.New("missing DACL")
	}
	control, _, err := sd.Control()
	if err != nil {
		return "", false, nil, err
	}
	list := make([]access, 0, dacl.AceCount)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return "", false, nil, err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE && ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE {
			return "", false, nil, errors.New("unexpected ACE type")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		list = append(list, access{sid.String(), uint32(ace.Mask), ace.Header.AceFlags, ace.Header.AceType})
	}
	return owner, control&windows.SE_DACL_PROTECTED != 0, list, nil
}

func matchDescriptor(actual *windows.SECURITY_DESCRIPTOR, expected string, checkOwner bool) error {
	want, err := windows.SecurityDescriptorFromString(expected)
	if err != nil {
		return err
	}
	read := func(sd *windows.SECURITY_DESCRIPTOR) (string, bool, []access, error) {
		if checkOwner {
			return descriptor(sd)
		}
		return aclEntries(sd, "")
	}
	owner, protected, list, err := read(actual)
	if err != nil {
		return err
	}
	wOwner, wProtected, wList, err := read(want)
	if err != nil {
		return err
	}
	if owner != wOwner || protected != wProtected || len(list) != len(wList) {
		return errors.New("unexpected owner or DACL")
	}
	// All expected ACEs are plain allows; order does not change their meaning.
	for _, entry := range wList {
		count := 0
		for _, found := range list {
			if found == entry {
				count++
			}
		}
		if count != 1 {
			return errors.New("unexpected access rights")
		}
	}
	return nil
}

func verifySDDL(actual, expected string) error {
	sd, err := windows.SecurityDescriptorFromString(actual)
	if err != nil {
		return err
	}
	return matchDescriptor(sd, expected, true)
}

func attributes(sddl string) (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa, nil
}

func inspectPath(path string, dir bool, access uint32, sddl string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	share := uint32(windows.FILE_SHARE_READ)
	if dir {
		share |= windows.FILE_SHARE_WRITE
	}
	h, err := windows.CreateFile(name, access|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != dir || (!dir && info.NumberOfLinks != 1) {
		return nil, fmt.Errorf("unexpected file type, reparse point or link: %s", path)
	}
	var final [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(h, &final[0], uint32(len(final)), 0)
	if err != nil || n >= uint32(len(final)) ||
		!strings.EqualFold(windows.UTF16ToString(final[:]), `\\?\`+path) {
		return nil, fmt.Errorf("unexpected resolved path: %s", path)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, ownerInfo)
	if err != nil {
		return nil, err
	}
	if sddl != "" {
		err = matchDescriptor(sd, sddl, true)
	} else {
		err = verifyWindowsParent(sd, filepath.Dir(path) == path)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ok = true
	return f, nil
}

func verifyWindowsParent(sd *windows.SECURITY_DESCRIPTOR, volume bool) error {
	owner, _, list, err := descriptor(sd)
	if err != nil {
		return err
	}
	trusted := func(sid string) bool {
		return sid == "S-1-5-18" || sid == "S-1-5-32-544" ||
			sid == "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464" // TrustedInstaller
	}
	if !trusted(owner) {
		return errors.New("untrusted system directory owner")
	}
	const fileDeleteChild = 0x40
	mutation := uint32(windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | fileDeleteChild |
		windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | windows.GENERIC_ALL | windows.GENERIC_WRITE)
	if !volume {
		mutation |= windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA
	}
	for _, entry := range list {
		if entry.typ == windows.ACCESS_ALLOWED_ACE_TYPE && entry.flags&windows.INHERIT_ONLY_ACE == 0 &&
			!trusted(entry.sid) && entry.mask&mutation != 0 {
			return errors.New("untrusted mutation rights on system directory")
		}
	}
	return nil
}

type systemPath struct {
	windows string
	root    string
	handles []*os.File
}

func systemPaths() (*systemPath, error) {
	dir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return nil, err
	}
	dir = filepath.Clean(dir)
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 || filepath.Dir(dir) != volume+`\` || windows.GetDriveType(windows.StringToUTF16Ptr(volume+`\`)) != windows.DRIVE_FIXED {
		return nil, errors.New("Windows directory is not directly on a fixed local volume")
	}
	s := &systemPath{windows: dir, root: filepath.Join(dir, rootName)}
	for _, parent := range []string{volume + `\`, dir} {
		if _, err := s.open(parent, true, 0, ""); err != nil {
			s.close()
			return nil, err
		}
	}
	return s, nil
}

func (s *systemPath) open(path string, dir bool, rights uint32, acl string) (*os.File, error) {
	f, err := inspectPath(path, dir, rights, acl)
	if err == nil {
		s.handles = append(s.handles, f)
	}
	return f, err
}

func (s *systemPath) close() {
	s.closeSince(0)
}

func (s *systemPath) closeSince(start int) {
	for i := len(s.handles) - 1; i >= start; i-- {
		s.handles[i].Close()
	}
	s.handles = s.handles[:start]
}

func saveNew(path string, data []byte, acl string, created func()) error {
	sa, err := attributes(acl)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(path), windows.GENERIC_WRITE, 0, sa,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	created()
	f := os.NewFile(uintptr(h), path)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func fileDigest(f *os.File) (string, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
