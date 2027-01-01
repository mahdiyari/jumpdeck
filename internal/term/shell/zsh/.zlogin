ZDOTDIR=$__jd_user
[[ -r $ZDOTDIR/.zlogin ]] && . $ZDOTDIR/.zlogin
[[ $ZDOTDIR == "$HOME" ]] && unset ZDOTDIR # the default. Exported, it makes root's zsh after su read this user's files
unset __jd_user __jd_zdotdir
