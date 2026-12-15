package cacheauth

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

const taskName = "Cleanup"

var errTaskObjectMissing = errors.New("cache task or folder does not exist")

func taskLookupError(err error) error {
	var hr *ole.OleError
	if errors.As(err, &hr) {
		code := hr.Code()
		// The inbox automation object wraps a missing task or folder in
		// DISP_E_EXCEPTION; the actual Win32 HRESULT is in EXCEPINFO.
		if ex, ok := hr.SubError().(ole.EXCEPINFO); code == 0x80020009 && ok {
			code = uintptr(ex.SCODE())
		}
		if code == 0x80070002 || code == 0x80070003 {
			return errTaskObjectMissing
		}
	}
	return err
}

func taskACL(sid string) string {
	return baseACL + "(A;;0x1200a9;;;" + sid + ")"
}

type scheduler interface {
	close()
	createFolder(string) error
	register(string, string) error
	verifyFolder(string) error
	verifyTask(string, string, bool) (string, bool, error)
	run() (windows.GUID, error)
	soleInstance() (windows.GUID, error)
	disableAndDrain() error
	deleteTask() error
	deleteFolder() error
}

type taskService struct {
	root, folder, task *ole.IDispatch
}

func dispatch(v *ole.VARIANT, err error) (*ole.IDispatch, error) {
	if err != nil {
		return nil, err
	}
	if v != nil && v.ToIDispatch() != nil {
		// Transfer the variant's reference to the caller.
		return v.ToIDispatch(), nil
	}
	if v != nil {
		v.Clear()
	}
	return nil, errors.New("Task Scheduler did not return an automation object")
}

func discard(v *ole.VARIANT, err error) error {
	if v != nil {
		v.Clear()
	}
	return err
}

func variantString(v *ole.VARIANT, err error) (string, error) {
	if err != nil {
		return "", err
	}
	defer v.Clear()
	if v.VT != ole.VT_BSTR {
		return "", errors.New("unexpected Task Scheduler response")
	}
	return v.ToString(), nil
}

func openScheduler() (scheduler, error) {
	runtime.LockOSThread()
	err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	var hr *ole.OleError
	if err != nil && (!errors.As(err, &hr) || hr.Code() != 1) { // S_FALSE is initialized
		runtime.UnlockOSThread()
		return nil, err
	}
	s := &taskService{}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	service, err := schedulerDispatch()
	if err != nil {
		return nil, err
	}
	defer service.Release()
	if err := discard(oleutil.CallMethod(service, "Connect")); err != nil {
		return nil, err
	}
	s.root, err = dispatch(oleutil.CallMethod(service, "GetFolder", `\`))
	ok = err == nil
	return s, err
}

func schedulerDispatch() (*ole.IDispatch, error) {
	// Load the inbox class factory from System32 directly. No user ProgID,
	// user COM class registration, PATH or working-directory lookup.
	factoryProc := windows.NewLazySystemDLL("taskschd.dll").NewProc("DllGetClassObject")
	if err := factoryProc.Find(); err != nil {
		return nil, err
	}
	clsid := ole.NewGUID("{0f87369f-a4e5-4cfc-bd3e-73e6154572dd}")
	iid := ole.NewGUID("{00000001-0000-0000-C000-000000000046}")
	var factory *struct{ vtable *[5]uintptr }
	hr, _, _ := factoryProc.Call(uintptr(unsafe.Pointer(clsid)), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&factory)))
	if int32(hr) < 0 {
		return nil, ole.NewError(hr)
	}
	defer syscall.SyscallN(factory.vtable[2], uintptr(unsafe.Pointer(factory)))
	var service *ole.IDispatch
	hr, _, _ = syscall.SyscallN(factory.vtable[3], uintptr(unsafe.Pointer(factory)), 0,
		uintptr(unsafe.Pointer(ole.IID_IDispatch)), uintptr(unsafe.Pointer(&service)))
	if int32(hr) < 0 {
		return nil, ole.NewError(hr)
	}
	return service, nil
}

func (s *taskService) close() {
	for _, entry := range []*ole.IDispatch{s.task, s.folder, s.root} {
		if entry != nil {
			entry.Release()
		}
	}
	ole.CoUninitialize()
	runtime.UnlockOSThread()
}

func (s *taskService) createFolder(sid string) error {
	var err error
	s.folder, err = dispatch(oleutil.CallMethod(s.root, "CreateFolder", rootName, taskACL(sid)))
	return err
}

func (s *taskService) register(sid, directory string) error {
	// CREATE only, no implicit principal ACE, no registration triggers.
	var err error
	s.task, err = dispatch(oleutil.CallMethod(s.folder, "RegisterTask", taskName, taskXML(directory),
		int32(2|16|32), "SYSTEM", nil, int32(5), taskACL(sid)))
	return err
}

func verifyTaskACL(object *ole.IDispatch, sid string) error {
	sddl, err := variantString(oleutil.CallMethod(object, "GetSecurityDescriptor", int32(ownerInfo)))
	if err != nil {
		return err
	}
	return verifySDDL(sddl, taskACL(sid))
}

func (s *taskService) verifyFolder(sid string) error {
	if s.folder == nil {
		var err error
		s.folder, err = dispatch(oleutil.CallMethod(s.root, "GetFolder", `\`+rootName))
		if err != nil {
			return taskLookupError(err)
		}
	}
	return verifyTaskACL(s.folder, sid)
}

func (s *taskService) verifyTask(sid, directory string, allowDisabled bool) (string, bool, error) {
	if s.task == nil {
		var err error
		s.task, err = dispatch(oleutil.CallMethod(s.folder, "GetTask", taskName))
		if err != nil {
			return "", false, taskLookupError(err)
		}
	}
	if err := verifyTaskACL(s.task, sid); err != nil {
		return "", false, err
	}
	definition, err := dispatch(oleutil.GetProperty(s.task, "Definition"))
	if err != nil {
		return "", false, err
	}
	defer definition.Release()
	principal, err := dispatch(oleutil.GetProperty(definition, "Principal"))
	if err != nil {
		return "", false, err
	}
	defer principal.Release()
	logon, err := oleutil.GetProperty(principal, "LogonType")
	if err != nil {
		return "", false, err
	}
	serviceLogon := logon.VT == ole.VT_I4 && logon.Val == 5
	logon.Clear()
	if !serviceLogon {
		return "", false, errors.New("cache task is not using service-account logon")
	}
	text, err := variantString(oleutil.GetProperty(s.task, "Xml"))
	if err != nil {
		return "", false, err
	}
	enabled, err := checkTaskXML(text, directory, allowDisabled)
	return digest([]byte(text)), enabled, err
}

func taskInstanceID(task *ole.IDispatch) (windows.GUID, error) {
	text, err := variantString(oleutil.GetProperty(task, "InstanceGuid"))
	if err != nil {
		return windows.GUID{}, err
	}
	id, err := windows.GUIDFromString(text)
	if err != nil || id == (windows.GUID{}) {
		return windows.GUID{}, errors.New("invalid running cache task instance GUID")
	}
	return id, nil
}

func (s *taskService) run() (windows.GUID, error) {
	task, err := dispatch(oleutil.CallMethod(s.task, "Run", nil))
	if err != nil {
		return windows.GUID{}, err
	}
	defer task.Release()
	return taskInstanceID(task)
}

func (s *taskService) soleInstance() (windows.GUID, error) {
	group, count, err := s.instances()
	if err != nil {
		return windows.GUID{}, err
	}
	defer group.Release()
	if count != 1 {
		return windows.GUID{}, errors.New("expected exactly one running cache task instance")
	}
	task, err := dispatch(oleutil.GetProperty(group, "Item", int32(1)))
	if err != nil {
		return windows.GUID{}, err
	}
	defer task.Release()
	return taskInstanceID(task)
}

func (s *taskService) instances() (*ole.IDispatch, int64, error) {
	group, err := dispatch(oleutil.CallMethod(s.task, "GetInstances", int32(0)))
	if err != nil {
		return nil, 0, err
	}
	count, err := oleutil.GetProperty(group, "Count")
	if err != nil {
		group.Release()
		return nil, 0, err
	}
	defer count.Clear()
	if count.VT != ole.VT_I4 || count.Val < 0 {
		group.Release()
		return nil, 0, errors.New("invalid running cache task count")
	}
	return group, count.Val, nil
}

func (s *taskService) disableAndDrain() error {
	if err := discard(oleutil.PutProperty(s.task, "Enabled", false)); err != nil {
		return err
	}
	deadline := time.Now().Add(35 * time.Second)
	for {
		group, count, err := s.instances()
		if err != nil {
			return err
		}
		group.Release()
		if count == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("task is disabled, but an existing instance has not drained; retry revocation")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (s *taskService) deleteTask() error {
	return discard(oleutil.CallMethod(s.folder, "DeleteTask", taskName, int32(0)))
}

func (s *taskService) deleteFolder() error {
	return discard(oleutil.CallMethod(s.root, "DeleteFolder", rootName, int32(0)))
}

func escapeXML(text string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(text))
	return b.String()
}

func taskXML(directory string) string {
	return `<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
<Principals><Principal id="Fixed"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
<Settings><MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy><DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries><StopIfGoingOnBatteries>false</StopIfGoingOnBatteries><AllowStartOnDemand>true</AllowStartOnDemand><Enabled>true</Enabled><ExecutionTimeLimit>PT30S</ExecutionTimeLimit></Settings>
<Actions Context="Fixed"><Exec><Command>` + escapeXML(filepath.Join(directory, helperName)) +
		`</Command><WorkingDirectory>` + escapeXML(directory) + `</WorkingDirectory></Exec></Actions></Task>`
}

func checkTaskXML(text, directory string, allowDisabled bool) (bool, error) {
	var def struct {
		XMLName  xml.Name `xml:"http://schemas.microsoft.com/windows/2004/02/mit/task Task"`
		Triggers []struct {
			Entries []struct{} `xml:",any"`
		} `xml:"Triggers"`
		Principals []struct {
			ID       string `xml:"id,attr"`
			User     string `xml:"UserId"`
			Group    string `xml:"GroupId"`
			Logon    string `xml:"LogonType"`
			RunLevel string `xml:"RunLevel"`
		} `xml:"Principals>Principal"`
		Settings []struct {
			Enabled  string `xml:"Enabled"`
			Demand   string `xml:"AllowStartOnDemand"`
			Multiple string `xml:"MultipleInstancesPolicy"`
			Limit    string `xml:"ExecutionTimeLimit"`
		} `xml:"Settings"`
		Actions []struct {
			Context string `xml:"Context,attr"`
			Entries []struct {
				XMLName     xml.Name
				Command     []string   `xml:"Command"`
				WorkingDir  []string   `xml:"WorkingDirectory"`
				Arguments   []string   `xml:"Arguments"`
				OtherFields []struct{} `xml:",any"`
			} `xml:",any"`
		} `xml:"Actions"`
	}
	decoder := xml.NewDecoder(strings.NewReader(strings.TrimPrefix(text, "\uFEFF")))
	decoder.CharsetReader = func(charset string, body io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "UTF-16") {
			return body, nil // The COM BSTR has already been converted to UTF-8.
		}
		return nil, fmt.Errorf("unsupported task XML encoding %s", charset)
	}
	if err := decoder.Decode(&def); err != nil {
		return false, err
	}
	invalid := errors.New("unexpected cache task definition")
	if len(def.Principals) != 1 || len(def.Actions) != 1 || len(def.Actions[0].Entries) != 1 || len(def.Settings) != 1 {
		return false, invalid
	}
	for _, trigger := range def.Triggers {
		if len(trigger.Entries) != 0 {
			return false, invalid
		}
	}
	p, a, s := def.Principals[0], def.Actions[0].Entries[0], def.Settings[0]
	// Scheduler may serialize the built-in account by name and omit the
	// default service-account logon type / enabled / demand fields.
	if p.ID != "Fixed" || def.Actions[0].Context != p.ID || p.Group != "" ||
		(p.User != "S-1-5-18" && !strings.EqualFold(p.User, "SYSTEM") && !strings.EqualFold(p.User, `NT AUTHORITY\SYSTEM`)) ||
		(p.Logon != "" && p.Logon != "ServiceAccount") || p.RunLevel != "HighestAvailable" ||
		a.XMLName.Space != def.XMLName.Space || a.XMLName.Local != "Exec" ||
		len(a.Command) != 1 || !strings.EqualFold(a.Command[0], filepath.Join(directory, helperName)) ||
		len(a.WorkingDir) != 1 || !strings.EqualFold(a.WorkingDir[0], directory) ||
		len(a.Arguments) != 0 || len(a.OtherFields) != 0 ||
		(s.Demand != "" && s.Demand != "true") ||
		(s.Multiple != "" && s.Multiple != "IgnoreNew") || s.Limit != "PT30S" {
		return false, invalid
	}
	switch s.Enabled {
	case "", "true":
		return true, nil
	case "false":
		if allowDisabled {
			return false, nil
		}
	}
	return false, fmt.Errorf("%w: disabled or invalid enabled flag", invalid)
}
