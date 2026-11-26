/*
 * Copyright (C) 2026 ResultV
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

import React, { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import wailsAPI from "../../utils/wailsAPI";
import { isInsecureSubscriptionError } from "../../utils/subscriptionSecurity";
import {
  isSubscriptionURL,
  isRoutingDeepLink,
  subscriptionLabelFromURL,
} from "../../utils/proxyParser";
import { useConfigContext } from "../../context/ConfigContext";
import { Button, Dialog } from "../kit";
import AddConfirmDialog from "../../views/redesign/AddConfirmDialog";

const DeepLinkImportModal = () => {
  const { t } = useTranslation();
  const {
    pendingDeepLink,
    setPendingDeepLink,
    handleBulkSaveProxies,
    setActiveTab,
    setSubscriptions,
    syncRoutingLists,
    showConfirmDialog,
  } = useConfigContext();

  const [stage, setStage] = useState("idle");
  const [pendingProxies, setPendingProxies] = useState([]);
  const [pendingRoutingLists, setPendingRoutingLists] = useState([]);
  const [routingProfile, setRoutingProfile] = useState(null);
  /* Списки маршрутизации из подписки по умолчанию не берём — как в макете. */
  const [routing, setRouting] = useState(false);
  const [error, setError] = useState("");
  const reqId = useRef(0);
  const isRoutingProfile = isRoutingDeepLink(pendingDeepLink);

  useEffect(() => {
    if (!pendingDeepLink) return;
    const text = pendingDeepLink.payload;
    const myReq = ++reqId.current;
    setStage("loading");
    setError("");
    setPendingProxies([]);
    setRoutingProfile(null);

    (async () => {
      try {
        if (isRoutingProfile) {
          const profile = await wailsAPI.previewRoutingDeepLink(text);
          if (myReq !== reqId.current) return;
          setRoutingProfile(profile);
          setStage("routing-preview");
          return;
        }

        // Go decodes subscription links received from the browser. Pasted
        // subscription links still carry the original resultv:// URL.
        let resolved = text;
        if (/^resultv:(\/\/)?/i.test(resolved)) {
          resolved = (await wailsAPI.decodeDeepLink(resolved)).trim();
        }
        let preview;
        if (isSubscriptionURL(resolved)) {
          try {
            preview = await wailsAPI.fetchSubscription(resolved);
          } catch (fetchErr) {
            if (!isInsecureSubscriptionError(fetchErr)) throw fetchErr;
            const ok = await showConfirmDialog({
              title: t("add.insecureSubscriptionTitle"),
              message: t("add.insecureSubscriptionMessage"),
              variant: "warning",
              confirmText: t("add.insecureSubscriptionConfirm"),
              cancelText: t("common.cancel"),
            });
            if (!ok) {
              if (myReq !== reqId.current) return;
              setError(t("add.insecureSubscriptionCancelled"));
              setStage("error");
              return;
            }
            preview = await wailsAPI.fetchSubscription(resolved, true);
          }
        } else {
          preview = await wailsAPI.parseSubscriptionText(resolved);
        }
        if (myReq !== reqId.current) return;
        const entries = preview?.proxies || [];
        const lists = preview?.routingLists || [];
        if (!entries || entries.length === 0) {
          setError(t("add.noProxiesFound") || "Серверы не найдены");
          setStage("error");
          return;
        }
        setPendingProxies(entries);
        setPendingRoutingLists(lists);
        setRouting(false);
        setStage("preview");
      } catch (e) {
        if (myReq !== reqId.current) return;
        setError(String(e?.message || e));
        setStage("error");
      }
    })();
  }, [pendingDeepLink, isRoutingProfile, showConfirmDialog, t]);

  const close = () => {
    reqId.current++;
    setStage("idle");
    setPendingProxies([]);
    setPendingRoutingLists([]);
    setRoutingProfile(null);
    setRouting(false);
    setError("");
    setPendingDeepLink(null);
  };

  const confirmRoutingProfile = async () => {
    const myReq = reqId.current;
    setStage("saving");
    try {
      await wailsAPI.importRoutingDeepLink(pendingDeepLink.payload, false);
      if (myReq === reqId.current) close();
    } catch (e) {
      if (myReq !== reqId.current) return;
      setError(String(e?.message || e));
      setStage("error");
    }
  };

  const handleConfirm = async (protocol) => {
    setStage("saving");
    try {
      const namedProxies = pendingProxies.map((p) => ({
        ...p,
        name:
          p.name || `${t("add.newServer")} ${new Date().toLocaleTimeString()}`,
      }));

      const subURL = namedProxies[0]?.subscriptionUrl;
      const allSameSubscription =
        subURL &&
        isSubscriptionURL(subURL) &&
        namedProxies.every((p) => p.subscriptionUrl === subURL);

      if (allSameSubscription) {
        const label = subscriptionLabelFromURL(subURL);
        let entries;
        let allowInsecure = false;
        for (;;) {
          try {
            entries = await wailsAPI.addSubscription(
              label,
              subURL,
              allowInsecure,
              pendingDeepLink.source,
              routing ? [] : pendingRoutingLists.map((rl) => rl.url),
            );
            break;
          } catch (err) {
            const msg = String(err?.message || err || "");
            if (isInsecureSubscriptionError(err) && !allowInsecure) {
              const ok = await showConfirmDialog({
                title: t("add.insecureSubscriptionTitle"),
                message: t("add.insecureSubscriptionMessage"),
                variant: "warning",
                confirmText: t("add.insecureSubscriptionConfirm"),
                cancelText: t("common.cancel"),
              });
              if (!ok) {
                setError(t("add.insecureSubscriptionCancelled"));
                setStage("error");
                return;
              }
              allowInsecure = true;
              continue;
            }
            if (msg.includes("уже добавлена")) {
              const cfg = await wailsAPI.getConfig();
              const existing = cfg.subscriptions?.find((s) => s.url === subURL);
              if (!existing) throw err;
              entries = await wailsAPI.refreshSubscription(existing.id);
              break;
            }
            throw err;
          }
        }
        const withNames = entries.map((p, i) => ({
          ...p,
          name:
            p.name ||
            `${t("add.newServer")} ${new Date().toLocaleTimeString()}-${i}`,
        }));
        await handleBulkSaveProxies(withNames, setActiveTab, protocol);
        const cfg = await wailsAPI.getConfig();
        if (cfg.subscriptions) setSubscriptions(cfg.subscriptions);
        if (cfg?.routingRules?.routingLists) syncRoutingLists(cfg.routingRules.routingLists);
      } else {
        await handleBulkSaveProxies(namedProxies, setActiveTab, protocol);
      }
      setActiveTab("list");
      close();
    } catch (e) {
      setError(String(e?.message || e));
      setStage("error");
    }
  };

  if (stage === "idle") return null;

  if (stage === "routing-preview") {
    return (
      <Dialog
        className="rv-dialog--routing-preview"
        icon="subrouting"
        title={t("routingProfiles.importTitle")}
        subtitle={routingProfile.name}
        onClose={close}
        actions={
          <>
            <Button onClick={close}>{t("common.cancel")}</Button>
            <Button variant="green" onClick={confirmRoutingProfile}>
              {t("routingProfiles.importConfirm")}
            </Button>
          </>
        }
      >
        <p className="rv-dialog__text">
          {t("routingProfiles.importSummary", {
            direct: (routingProfile.directSites?.length || 0) + (routingProfile.directIp?.length || 0),
            proxy: (routingProfile.proxySites?.length || 0) + (routingProfile.proxyIp?.length || 0),
            block: (routingProfile.blockSites?.length || 0) + (routingProfile.blockIp?.length || 0),
          })}
        </p>
      </Dialog>
    );
  }

  /*
   * Найденное показывает то же окно, что и страница добавления: своего вида у
   * ссылки в макете нет, ход один и тот же.
   */
  if (stage === "preview") {
    return (
      <AddConfirmDialog
        proxies={pendingProxies}
        routingLists={pendingRoutingLists}
        routing={routing}
        onRoutingChange={setRouting}
        onCancel={close}
        /* Протокол ссылки несут в себе, подставлять нечего. */
        onConfirm={() => handleConfirm(null)}
      />
    );
  }

  if (stage === "error") {
    return (
      <Dialog
        variant="error"
        icon="alert"
        title={t("deeplink.errorTitle")}
        onClose={close}
        actions={
          <Button variant="red" onClick={close}>
            {t("common.close")}
          </Button>
        }
      >
        <p className="rv-dialog__text">{error}</p>
      </Dialog>
    );
  }

  /*
   * Ожидание. Кадра на него в макете нет, поэтому взято то же окно с щитом:
   * заголовок и строка о том, что происходит. Значок при этом дышит — так же
   * ждала прежняя версия окна, и без движения непонятно, живо ли приложение.
   *
   * Пока идёт запись, закрывать нечего: ход уже не отменить.
   */
  const progressText = isRoutingProfile
    ? (stage === "saving" ? "routingProfiles.importSaving" : "routingProfiles.importLoading")
    : (stage === "saving" ? "deeplink.savingDesc" : "deeplink.loadingDesc");

  return (
    <Dialog
      icon={isRoutingProfile ? "subrouting" : "shield"}
      title={t(isRoutingProfile ? "routingProfiles.importTitle" : "deeplink.loadingTitle")}
      onClose={stage === "saving" ? undefined : close}
      showClose={false}
      className="rv-dialog--busy"
    >
      <p className="rv-dialog__text">{t(progressText)}</p>
    </Dialog>
  );
};

export default DeepLinkImportModal;
