package service

import "testing"

func TestTheMachinesPathGetsOneEntryAndLosesOnlyThat(t *testing.T) {
	const dir = `C:\Program Files\thinkpol`
	for _, c := range []struct{ name, value, with, without string }{
		{"empty", ``, dir, ``},
		{"others", `%SystemRoot%\system32;C:\Tools\`, `%SystemRoot%\system32;C:\Tools\;` + dir, `%SystemRoot%\system32;C:\Tools\`},
		{"empty entries", `C:\a;;C:\b;`, `C:\a;;C:\b;;` + dir, `C:\a;;C:\b;`},
		{"there, in another case and with a backslash", `C:\a;c:\program files\THINKPOL\;C:\b`, `C:\a;c:\program files\THINKPOL\;C:\b`, `C:\a;C:\b`},
		{"alone", dir, dir, ``},
		{"names that only begin or end like it", dir + `2;D:\x` + dir[2:] + `\bin`, dir + `2;D:\x` + dir[2:] + `\bin;` + dir, dir + `2;D:\x` + dir[2:] + `\bin`},
	} {
		t.Run(c.name, func(t *testing.T) {
			with := withDir(c.value, dir)
			if with != c.with {
				t.Errorf("with it: %q, want %q", with, c.with)
			}
			if again := withDir(with, dir); again != with {
				t.Errorf("added twice: %q", again)
			}
			if got := withoutDir(with, dir); got != c.without {
				t.Errorf("without it: %q, want %q", got, c.without)
			}
		})
	}
}
