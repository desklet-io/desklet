package credentials

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func protectDir(dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("protect config dir: %w", err)
	}

	want, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)", user.User.Sid))
	if err != nil {
		return fmt.Errorf("protect config dir: %w", err)
	}

	// setting a DACL rewrites every child's inherited entries, so the host folder is walked only once
	have, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err == nil && have.String() == want.String() {
		return nil
	}

	dacl, _, err := want.DACL()
	if err != nil {
		return fmt.Errorf("protect config dir: %w", err)
	}
	err = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	if err != nil {
		return fmt.Errorf("protect config dir: %w", err)
	}
	return nil
}
