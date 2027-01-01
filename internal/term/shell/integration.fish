# Jumpdeck shell integration, sourced with fish -C after the user's config.
# OSC 7 (cwd), OSC 133 (prompt/command marks), OSC 2 (title via fish_title). Inside Jumpdeck's tmux
# (JUMPDECK_TMUX, set at launch in place of TMUX), OSC 7/133 go through DCS passthrough because tmux
# would swallow them.
set -l native_marks 0
if set -q JUMPDECK_TMUX
    function __jd_osc
        printf '\ePtmux;\e\e]%s\a\e\\\\' $argv[1]
    end
else
    function __jd_osc
        printf '\e]%s\a' $argv[1]
    end
    # Fish 4.0 emits OSC 133 unconditionally; 4.1+ has a feature flag.
    if string match -q '4.0.*' "$version"; or status test-feature mark-prompt
        set native_marks 1
    end
end
set -e JUMPDECK_TMUX

if test $native_marks = 0
    function __jd_prompt --on-event fish_prompt
        __jd_osc "7;file://$hostname"(string escape --style=url -- $PWD)
        __jd_osc '133;A'
    end

    function __jd_preexec --on-event fish_preexec
        __jd_osc '133;C'
    end

    function __jd_postexec --on-event fish_postexec
        __jd_osc "133;D;$status"
    end
end

# Fish added the input boundary in 4.3.
if test $native_marks = 0; or string match -qr '^4\.[0-2]\.' "$version"
    functions --copy fish_prompt __jd_fish_prompt
    function fish_prompt
        __jd_fish_prompt
        __jd_osc '133;B'
    end
end

if test (functions --details fish_title) = "$__fish_data_dir/functions/fish_title.fish"
    function fish_title
        if set -q argv[1]
            string replace -ra -- '[\x00-\x1f\x7f-\x9f]' '' $argv[1]
            return
        end
        set -l fish_prompt_pwd_dir_length 0
        string replace -ra -- '[\x00-\x1f\x7f-\x9f]' '' "$USER@"(prompt_hostname)": "(prompt_pwd)
    end
end
