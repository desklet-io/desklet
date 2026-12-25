package service

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"unicode/utf16"
)

const taskName = "Desklet Host"

type schtasks struct {
	run  Runner
	user string
}

func (s *schtasks) location() string {
	return `Task Scheduler: \` + taskName
}

func (s *schtasks) available(context.Context) error {
	return nil
}

func (s *schtasks) hint() string {
	return ""
}

func (s *schtasks) install(ctx context.Context, spec Spec) error {
	f, err := os.CreateTemp("", "desklet-host-*.xml")
	if err != nil {
		return fmt.Errorf("create task file: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()

	_, err = f.Write(utf16File(taskXML(spec, s.user)))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write task file: %w", err)
	}

	out, err := s.run.Run(ctx, "schtasks", "/Create", "/TN", taskName, "/XML", f.Name(), "/F")
	if err := runErr("schtasks /Create", out, err); err != nil {
		return err
	}

	_, _ = s.run.Run(ctx, "schtasks", "/End", "/TN", taskName)
	out, err = s.run.Run(ctx, "schtasks", "/Run", "/TN", taskName)
	return runErr("schtasks /Run", out, err)
}

func (s *schtasks) uninstall(ctx context.Context) error {
	if _, err := s.run.Run(ctx, "schtasks", "/Query", "/TN", taskName); err != nil {
		return nil
	}

	_, _ = s.run.Run(ctx, "schtasks", "/End", "/TN", taskName)
	out, err := s.run.Run(ctx, "schtasks", "/Delete", "/TN", taskName, "/F")
	return runErr("schtasks /Delete", out, err)
}

func (s *schtasks) state(ctx context.Context) (installed, running bool, err error) {
	out, err := s.run.Run(ctx, "schtasks", "/Query", "/TN", taskName, "/FO", "CSV", "/NH")
	if err != nil {
		return false, false, nil
	}
	return true, strings.Contains(string(out), `"Running"`), nil
}

func taskXML(spec Spec, user string) string {
	args := make([]string, 0, len(spec.Args))
	for _, arg := range spec.Args {
		args = append(args, windowsQuote(arg))
	}

	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Desklet Host</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>` + xmlText(user) + `</UserId>
      <Repetition>
        <Interval>PT5M</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + xmlText(user) + `</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>` + xmlText(spec.Exe) + `</Command>
      <Arguments>` + xmlText(strings.Join(args, " ")) + `</Arguments>
    </Exec>
  </Actions>
</Task>
`
}

func utf16File(s string) []byte {
	units := append([]uint16{0xfeff}, utf16.Encode([]rune(strings.ReplaceAll(s, "\n", "\r\n")))...)
	out := make([]byte, 0, 2*len(units))
	for _, u := range units {
		out = binary.LittleEndian.AppendUint16(out, u)
	}
	return out
}

func windowsQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"") {
		return s
	}

	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		switch c {
		case '\\':
			slashes++
			continue
		case '"':
			b.WriteString(strings.Repeat(`\`, 2*slashes+1))
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
		}
		slashes = 0
		b.WriteRune(c)
	}
	b.WriteString(strings.Repeat(`\`, 2*slashes))
	b.WriteByte('"')
	return b.String()
}
