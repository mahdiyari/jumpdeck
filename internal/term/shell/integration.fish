# Jumpdeck shell integration, sourced with fish -C after the user's config.
# OSC 7 (cwd), OSC 133 (prompt/command marks), OSC 2 (title via fish_title). Inside Jumpdeck's tmux
# (JUMPDECK_TMUX, set at launch in place of TMUX), OSC 7/133 go through DCS passthrough because tmux
# would swallow them.
if set -q JUMPDECK_TMUX
    function __jd_osc
        printf '\ePtmux;\e\e]%s\a\e\\\\' $argv[1]
    end
else
    function __jd_osc
        printf '\e]%s\a' $argv[1]
    end
end
set -e JUMPDECK_TMUX

function __jd_prompt --on-event fish_prompt
    __jd_osc "7;file://$hostname"(string escape --style=url -- $PWD)
    __jd_osc '133;A'
end

# The fish_prompt event fires before the prompt is rendered. Mark input after its last character.
functions --copy fish_prompt __jd_fish_prompt
function fish_prompt
    __jd_fish_prompt
    __jd_osc '133;B'
end

function __jd_preexec --on-event fish_preexec
    __jd_osc '133;C'
end

function __jd_postexec --on-event fish_postexec
    __jd_osc "133;D;$status"
end

function fish_title
    if set -q argv[1]
        echo -- $argv[1]
        return
    end
    set -l fish_prompt_pwd_dir_length 0
    echo -- "$USER@"(prompt_hostname)": "(prompt_pwd)
end
