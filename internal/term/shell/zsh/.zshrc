ZDOTDIR=$__jd_user
[[ ${HISTFILE-} == $__jd_zdotdir/* ]] && HISTFILE=$ZDOTDIR/.zsh_history # macOS's /etc/zshrc puts it in ZDOTDIR
[[ -r $ZDOTDIR/.zshrc ]] && . $ZDOTDIR/.zshrc
__jd_user=$ZDOTDIR
ZDOTDIR=$__jd_zdotdir

# OSC 7 (cwd), OSC 133 (prompt/command marks), OSC 2 (title). Inside Jumpdeck's tmux (JUMPDECK_TMUX, set at
# launch in place of TMUX), OSC 7/133 go through DCS passthrough because tmux would swallow them; titles
# reach the browser via set-titles.
if [[ -n ${JUMPDECK_TMUX-} ]]; then
	__jd_osc() { printf '\ePtmux;\e\e]%s\a\e\\' "$1" }
else
	__jd_osc() { printf '\e]%s\a' "$1" }
fi
unset JUMPDECK_TMUX

# First precmd hook: sees the command's exit status.
__jd_precmd() {
	local ec=$?
	(( ${__jd_ran:-0} )) && __jd_osc "133;D;$ec"
	__jd_ran=0
}

# Last precmd hook: right before the prompt is drawn.
__jd_prompt() {
	setopt localoptions extendedglob nomultibyte
	__jd_osc "7;file://$HOST${PWD//(#m)[^A-Za-z0-9\/._~-]/%${(l:2::0:)$(( [##16] #MATCH & 255 ))}}"
	print -Pn '\e]2;%n@%m: %~\a'
	__jd_osc '133;A'
	[[ $PS1 == *"$__jd_b"* ]] || PS1+=$__jd_b
}

__jd_preexec() {
	__jd_ran=1
	__jd_osc '133;C'
	print -rn -- $'\e]2;'"${1//[[:cntrl:]]}"$'\a'
}

__jd_b="%{$(__jd_osc '133;B')%}"
precmd_functions=(__jd_precmd ${precmd_functions[@]-} __jd_prompt)
preexec_functions=(__jd_preexec ${preexec_functions[@]-})
