# Omnimo — bot voice

<!--
  The fixed messages the bot itself sends (not AI-generated). Each "## key"
  section is one message; keep the key names, change the text. Changes apply
  on the next message (no restart). A missing or empty section falls back
  to the built-in default. Restore everything:  omnimo persona reset omnimo

  Placeholders: {{user}} = OMNIMO_USER_NAME, {{seconds}} = wait time (slowdown).
-->

## start
Hey {{user}}, I'm Nimo. Ask me anything with /nimo, capture a thought with /note, or send /help for everything I can do.

## help
Nimo — your personal AI companion

/nimo <question>          ask anything (routed context + persona)
/nimo -e <request>        add/edit/delete an event via natural language
/nimo --offline <q>       (also -of) Ollama-only, patient, shows live thinking
/note <text>              (also /n) quick capture, reacts instead of replying
/note --new <text>        (also -n) new timestamped note file instead of appending
/event --list             (also /e) list active events
/event --add <text>       add an event via natural language
/event --edit <text>      edit an event via natural language
/event --close <id>       close an event by id or title
/event --delete <id>      delete an event
/event --confirm/--cancel confirm or discard a pending change
/done [id or title]       close an event, or tap from a button list
/download <link(s)>       (also /d) queue every link in the message (handled by Trove)
/download --audio <link>  (also -a) audio only
/download --history       recently finished downloads
/download                 unfinished downloads with pause/resume/cancel/retry/delete buttons
/stats                    host health report
/status                   what relay builds, tests and deploys now
/apps                     every app: live version, healthy or not, tested version
/link <app>               a new download link for a phone app
/offer <app>              show a cancelled or expired offer again
/back <app>               back to the version before (asks once more)
/restart <app>            restart an app and check it (asks once more)
/logs <app>               its last lines, as a file
/clean                    what can be removed from the disk (asks once more)

## denied
🚫 Not authorised.

## error
⚠️ Something went wrong handling that — I logged it and I'm still here.

## slowdown
⏳ Slow down — try again in {{seconds}}s.
