package main

const words = "list info start stop reboot force-off pause resume create delete console exec snapshot backup migrate export import plan apply host cluster attest server mcp remote completion version help"

const serverWords = "list info services service updates update run containers add remove"

var completions = map[string]string{
	"bash": `# source <(virtomir completion bash)
_virtomir() {
	local cur=${COMP_WORDS[COMP_CWORD]}
	if [ "$COMP_CWORD" -eq 1 ]; then
		COMPREPLY=($(compgen -W "` + words + `" -- "$cur"))
		return
	fi
	case ${COMP_WORDS[1]} in
	snapshot) [ "$COMP_CWORD" -eq 2 ] && COMPREPLY=($(compgen -W "list create restore delete" -- "$cur")) && return ;;
	server) [ "$COMP_CWORD" -eq 2 ] && COMPREPLY=($(compgen -W "` + serverWords + `" -- "$cur")) && return ;;
	remote) [ "$COMP_CWORD" -eq 2 ] && COMPREPLY=($(compgen -W "add list use remove" -- "$cur")); return ;;
	import) COMPREPLY=($(compgen -f -- "$cur")); return ;;
	create | list | host | cluster) return ;;
	esac
	COMPREPLY=($(compgen -W "$(virtomir complete-names 2>/dev/null)" -- "$cur"))
}
complete -F _virtomir virtomir
`,
	"zsh": `#compdef virtomir
# virtomir completion zsh > "${fpath[1]}/_virtomir"
_virtomir() {
	if (( CURRENT == 2 )); then
		compadd ` + words + `
	elif [[ $words[2] == snapshot && CURRENT -eq 3 ]]; then
		compadd list create restore delete
	elif [[ $words[2] == server && CURRENT -eq 3 ]]; then
		compadd ` + serverWords + `
	elif [[ $words[2] == remote ]]; then
		(( CURRENT == 3 )) && compadd add list use remove
	elif [[ $words[2] == import ]]; then
		_files
	elif [[ $words[2] != (create|list|host|cluster) ]]; then
		compadd ${(f)"$(virtomir complete-names 2>/dev/null)"}
	fi
}
compdef _virtomir virtomir
`,
	"fish": `# virtomir completion fish > ~/.config/fish/completions/virtomir.fish
complete -c virtomir -f
complete -c virtomir -n __fish_use_subcommand -a "` + words + `"
complete -c virtomir -n "__fish_seen_subcommand_from snapshot" -a "list create restore delete"
complete -c virtomir -n "__fish_seen_subcommand_from server" -a "` + serverWords + `"
complete -c virtomir -n "__fish_seen_subcommand_from remote" -a "add list use remove"
complete -c virtomir -n "__fish_seen_subcommand_from info start stop reboot force-off pause resume delete console exec snapshot backup migrate export" -a "(virtomir complete-names 2>/dev/null)"
`,
}
