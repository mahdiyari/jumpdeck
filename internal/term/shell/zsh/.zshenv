# Jumpdeck starts zsh with ZDOTDIR here. Each file loads the user's own with their ZDOTDIR, then points back here.
__jd_zdotdir=$ZDOTDIR
ZDOTDIR=$HOME
[[ -r $ZDOTDIR/.zshenv ]] && . $ZDOTDIR/.zshenv
__jd_user=$ZDOTDIR
ZDOTDIR=$__jd_zdotdir
