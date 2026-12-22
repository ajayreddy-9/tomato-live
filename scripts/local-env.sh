#!/bin/sh
set -eu
umask 077
set -C
{
 cat .env.example
 printf 'JWT_SECRET=%s\nWEBHOOK_SECRET=%s\n' "$(openssl rand -hex 32)" "$(openssl rand -hex 32)"
} > .env
