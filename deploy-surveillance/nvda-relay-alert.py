#!/usr/bin/python3
"""Surveille le relais NVDA Remote depuis IT1 et prévient par email.

Lancé chaque minute par nvda-relay-alert.timer. Un email part après trois
échecs de suite, puis un autre au rétablissement. Un certificat qui expire
bientôt est signalé une fois par jour.

  --essai     envoie un email d'essai
  --afficher  affiche les emails au lieu de les envoyer
"""
import base64
import http.client
import json
import os
import socket
import ssl
import subprocess
import sys
import time
from email.utils import formatdate

HOST = os.environ.get("NVDA_HOST", "nvdaremote.accessolutions.fr")
WEB_PORT = int(os.environ.get("NVDA_WEB_PORT", "443"))
RAW_PORT = int(os.environ.get("NVDA_RAW_PORT", "6837"))
CERT_DAYS = int(os.environ.get("NVDA_CERT_DAYS", "20"))
STATE = os.environ.get("NVDA_STATE", "/var/lib/nvda-relay-alert/state.json")
MAINTENANCE = "/root/nvda-vm200-maintenance"
FAILURES = 3
SENDER = "acces-solutions@orange.fr"
RECIPIENT = "ddm@accessolutions.fr"
# Nom reconnu par le relais : ces contrôles n'entrent pas dans son historique.
PROBE_NAME = "watchdog.invalid"


def send(subject, body):
    encoded = base64.b64encode(subject.encode()).decode()
    message = (
        f"From: {SENDER}\nTo: {RECIPIENT}\nSubject: =?UTF-8?B?{encoded}?=\n"
        "MIME-Version: 1.0\nContent-Type: text/plain; charset=UTF-8\n"
        f"Content-Transfer-Encoding: 8bit\nDate: {formatdate(localtime=True)}\n\n{body}\n"
    )
    if "--afficher" in sys.argv:
        print(subject, "|", body)
        return
    subprocess.run(["/usr/sbin/sendmail", "-f", SENDER, "-t", "-oi"],
                   input=message.encode(), check=True, timeout=30)


def check():
    """Renvoie (problème ou None, jours restants du certificat ou None)."""
    days = None
    try:
        web = http.client.HTTPSConnection(HOST, WEB_PORT, timeout=10,
                                          context=ssl.create_default_context())
        try:
            web.connect()
            end = ssl.cert_time_to_seconds(web.sock.getpeercert()["notAfter"])
            days = (end - time.time()) / 86400
            web.request("GET", "/admin/login")
            status = web.getresponse().status
        finally:
            web.close()
        if status != 200:
            return f"port {WEB_PORT} : réponse {status}", days
    except (OSError, http.client.HTTPException) as error:
        return f"port {WEB_PORT} : {error}", days
    context = ssl.create_default_context()
    context.check_hostname = False
    context.verify_mode = ssl.CERT_NONE
    try:
        with socket.create_connection((HOST, RAW_PORT), 10) as raw:
            with context.wrap_socket(raw, server_hostname=PROBE_NAME):
                pass
    except OSError as error:
        return f"port {RAW_PORT} : {error}", days
    return None, days


def load():
    try:
        with open(STATE, encoding="utf-8") as file:
            return json.load(file)
    except (OSError, ValueError):
        return {}


def save(state):
    os.makedirs(os.path.dirname(STATE), exist_ok=True)
    with open(STATE + ".tmp", "w", encoding="utf-8") as file:
        json.dump(state, file)
    os.replace(STATE + ".tmp", STATE)


def main():
    if "--essai" in sys.argv:
        send("NVDA Remote : essai de l'alerte",
             "Ceci est un essai, tout va bien.\n\n"
             "Un email comme celui-ci arrivera si le relais ne répond plus pendant "
             "trois minutes, quand il répondra de nouveau, ou si son certificat "
             f"expire dans moins de {CERT_DAYS} jours.")
        return
    if os.path.exists(MAINTENANCE):
        return
    state = load()
    problem, days = check()
    # L'état n'avance qu'une fois l'email accepté : sinon il est retenté.
    try:
        if problem:
            print("échec :", problem)
            state["failures"] = state.get("failures", 0) + 1
            if state["failures"] >= FAILURES and not state.get("alerted"):
                send("NVDA Remote : le relais ne répond plus",
                     f"Le relais {HOST} ne répond plus depuis environ "
                     f"{state['failures']} minutes.\n\nDétail : {problem}")
                state["alerted"] = True
        else:
            if state.get("alerted"):
                send("NVDA Remote : le relais répond de nouveau",
                     f"Le relais {HOST} répond de nouveau normalement.")
            state["failures"], state["alerted"] = 0, False
        today = time.strftime("%Y-%m-%d")
        if days is not None and days < CERT_DAYS and state.get("cert") != today:
            send(f"NVDA Remote : certificat valable encore {int(days)} jours",
                 f"Le certificat de {HOST} expire dans {int(days)} jours et n'a pas "
                 "été renouvelé.\n\nJournal sur la VM 200 : "
                 "/var/log/nvdaremote-certbot-renew.log")
            state["cert"] = today
    finally:
        save(state)


if __name__ == "__main__":
    main()
