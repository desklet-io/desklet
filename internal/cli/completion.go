package cli

import (
	"io"
)

type CompletionCommand struct {
	CommonHandler
	Args struct {
		Shell string `positional-arg-name:"shell" description:"bash, zsh, fish or powershell" required:"yes"`
	} `positional-args:"yes"`
}

var completionScripts = map[string]string{
	"bash": `_desklet() {
    local args=("${COMP_WORDS[@]:1:$COMP_CWORD}")
    local IFS=$'\n'
    COMPREPLY=($(GO_FLAGS_COMPLETION=1 "${COMP_WORDS[0]}" "${args[@]}" 2>/dev/null))
    return 0
}
complete -o default -F _desklet desklet
`,
	"zsh": `#compdef desklet

_desklet() {
    local -a items
    items=("${(@f)$(GO_FLAGS_COMPLETION=1 "${words[1]}" "${(@)words[2,$CURRENT]}" 2>/dev/null)}")
    if [[ -n "${items[1]}" ]]; then
        compadd -Q -- "${items[@]}"
    else
        _files
    fi
}

if [[ "${funcstack[1]}" == "_desklet" ]]; then
    _desklet "$@"
else
    compdef _desklet desklet
fi
`,
	"fish": `function __desklet_complete
    set -l args (commandline -opc)
    set -e args[1]
    set -l items (env GO_FLAGS_COMPLETION=1 desklet $args (commandline -ct) 2>/dev/null)
    if test (count $items) -gt 0
        printf '%s\n' $items
    else
        __fish_complete_path (commandline -ct)
    end
end
complete -c desklet -f -a '(__desklet_complete)'
`,
	"powershell": `Register-ArgumentCompleter -Native -CommandName desklet -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $words = @($commandAst.CommandElements | Select-Object -Skip 1 | ForEach-Object { $_.ToString() })
    if ($wordToComplete -eq '') {
        $passing = Get-Variable PSNativeCommandArgumentPassing -ValueOnly -ErrorAction Ignore
        $words += if ($passing -and $passing -ne 'Legacy') { '' } else { '""' }
    }
    $env:GO_FLAGS_COMPLETION = '1'
    try { $items = & desklet @words 2>$null } finally { Remove-Item Env:GO_FLAGS_COMPLETION }
    $items | ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_) }
}
`,
}

func (cmd *CompletionCommand) Execute([]string) error {
	script, ok := completionScripts[cmd.Args.Shell]
	if !ok {
		return usageError("invalid shell %q: use bash, zsh, fish or powershell", cmd.Args.Shell)
	}
	_, err := io.WriteString(cmd.Stdout, script)
	return err
}
