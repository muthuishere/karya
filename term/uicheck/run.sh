#!/bin/sh
# Karya UI check in a real terminal: opens a Ghostty window running
# `karya --bypass` in a fresh scratch folder, drives it with aos (focus-free
# tab send), and saves a screenshot per step. Usage: uicheck/run.sh [outdir]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$(mktemp -d)/karya-ui}
name=uicheck-$$
work=$(mktemp -d)/$name # Karya puts the folder in the window title: screenshots find it by name
mkdir -p "$out" "$work"
tab=$(aos tab open --app=Ghostty --new-window --cwd="$work" --title=karya-uicheck --command="karya --bypass" --background | tail -1)
sed -e "s#TAB#$tab#g" -e "s#OUT#$out#g" -e "s#TITLE#$name#g" "$here/karya-ui.yaml" > "$out/run.yaml"
aos batch "$out/run.yaml"
echo "screenshots: $out"
echo "work folder: $work"
