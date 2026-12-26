#!/usr/bin/env bash
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "usage: spam-data.sh <directory>" >&2
  exit 2
fi

mkdir -p "$1"
cd "$1"

fetch() {
  if [ ! -s "$1" ]; then
    curl --fail --silent --show-error --location --retry 5 --output "$1.part" "$3"
    mv "$1.part" "$1"
  fi
  echo "$2  $1" | shasum -a 256 --check --quiet
}

hub=https://huggingface.co/datasets
fetch youtube.zip bd6182891adb3cfc8334b82c062176dfbebc563bf0ba07e31c2645f916865a0a https://archive.ics.uci.edu/static/public/380/youtube+spam+collection.zip
fetch sms.zip 1587ea43e58e82b14ff1f5425c88e17f8496bfcdb67a583dbff9eefaf9963ce3 https://archive.ics.uci.edu/static/public/228/sms+spam+collection.zip
fetch telegram.csv e37aad7084aace8957b0c94d09760db2bb69b6ce2bba12587f3008ad867fc58c "$hub/thehamkercat/telegram-spam-ham/resolve/dbf0a97b4b8cb0a8223378c85b6fc7e4526d43fb/dataset.csv"
fetch russian.csv 1e024035ddbe601312cac2c3c5ce17287f4fb1069906c2cb2b3a57d2fa05c4cf "$hub/DmitryKRX/anti_spam_ru/resolve/989196709d355b7578a148b65b887a3df4b94bc7/df.csv"

unzip -oq youtube.zip 'Youtube*.csv' -d youtube
unzip -oq sms.zip SMSSpamCollection

if [ ! -s questions.jsonl ]; then
  rm -f questions.part
  for language in cs-CZ de-DE en-AU en-GB en-US es-ES fr-FR it-IT ko-KR nl-NL pl-PL pt-PT ru-RU zh-CN; do
    offset=0
    total=1
    while [ "$offset" -lt "$total" ]; do
      page=$(curl --fail --silent --show-error --retry 8 --retry-all-errors --retry-delay 10 \
        "https://datasets-server.huggingface.co/rows?dataset=PolyAI/minds14&config=$language&split=train&offset=$offset&length=100")
      total=$(jq .num_rows_total <<< "$page")
      jq --compact-output --arg language "$language" '.rows[] | {language: $language, text: .row.transcription}' <<< "$page" >> questions.part
      offset=$((offset + 100))
    done
  done
  mv questions.part questions.jsonl
fi
echo "1e7e34a25b955c409d63acd920b7cb8fde1805858f73473f50261b8c6c3e891e  questions.jsonl" | shasum -a 256 --check --quiet
