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

import { useState, useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { EventsOn, EventsOff } from "../../wailsjs/runtime/runtime";
import wailsAPI from "../utils/wailsAPI";

export const KILLSWITCH_DIALOG_ID = "killswitch-emergency";

export const useDaemonStatus = (
    isConnected,
    setIsConnected,
    setIsConnecting,
    proxies,
    failedProxy,
    setFailedProxy,
    setActiveProxy,
    isSwitchingRef,
    addLog,
    activeProxy,
    statusGenerationRef,
    showAlertDialog,
    dismissAlertDialog,
) => {
    const { t } = useTranslation();
    const [isProxyDead, setIsProxyDead] = useState(false);
    const [stats, setStats] = useState({ download: 0, upload: 0 });
    const [speedHistory, setSpeedHistory] = useState({
        down: new Array(20).fill(0),
        up: new Array(20).fill(0),
    });
    const [uptime, setUptime] = useState(0);
    const [daemonStatus, setDaemonStatus] = useState("checking");
    const prevProxyDead = useRef(false);
    const emergencyPopupShownRef = useRef(false);
    const emergencyActionInFlightRef = useRef(false);
    const statusErrorStreakRef = useRef(0);
    const daemonStatusRef = useRef(daemonStatus);
    daemonStatusRef.current = daemonStatus;
    const latestRef = useRef({});
    latestRef.current = {
        isConnected,
        proxies,
        failedProxy,
        activeProxy,
        addLog,
        showAlertDialog,
        dismissAlertDialog,
        t,
    };
    const wasIdleZeroRef = useRef(true);

    useEffect(() => {
        const resolveActiveProxy = (data) => {
            if (!data.currentProxy) return;
            const { proxies: curProxies, activeProxy: curActive } = latestRef.current;
            const currentID = String(data.currentProxy.id || "").trim();
            const currentIP = String(data.currentProxy.ip || "").trim().toLowerCase();
            const currentType = String(data.currentProxy.type || "").trim().toLowerCase();
            const currentPort = Number(data.currentProxy.port || 0);
            const localMatchedProxy = curProxies.find((p) => {
                if (p.type?.toUpperCase() === "SECTION") {
                    return false;
                }
                const proxyID = String(p.id || "").trim();
                if (currentID && proxyID && proxyID === currentID) {
                    return true;
                }
                if (currentID) {
                    return false;
                }
                const proxyIP = String(p.ip || "").trim().toLowerCase();
                const proxyType = String(p.type || "").trim().toLowerCase();
                const proxyPort = Number(p.port || 0);
                return (
                    proxyIP === currentIP &&
                    proxyPort === currentPort &&
                    proxyType === currentType
                );
            });

            let resolvedProxy = localMatchedProxy || data.currentProxy;

            const haveDefinitiveIDMatch =
                currentID &&
                localMatchedProxy &&
                String(localMatchedProxy.id || "").trim() === currentID;

            if (
                curActive &&
                curActive.type?.toUpperCase() !== "AUTO" &&
                !haveDefinitiveIDMatch
            ) {
                const activeIP = String(curActive.ip || "").trim().toLowerCase();
                const activePort = Number(curActive.port || 0);
                const activeType = String(curActive.type || "").trim().toLowerCase();
                if (
                    activeIP === currentIP &&
                    activePort === currentPort &&
                    activeType === currentType
                ) {
                    resolvedProxy = curActive;
                }
            } else if (localMatchedProxy && curActive?.type?.toUpperCase() === "AUTO") {
                try {
                    const extra =
                        typeof curActive.extra === "string"
                            ? JSON.parse(curActive.extra)
                            : curActive.extra || {};
                    const memberIds = (extra.members || []).map(String);
                    if (memberIds.includes(String(localMatchedProxy.id))) {
                        resolvedProxy = curActive;
                    }
                } catch (e) {
                    // ignore
                }
            }

            if (
                resolvedProxy &&
                String(resolvedProxy.type || "").toUpperCase() !== "SECTION"
            ) {
                // Avoid unnecessary state updates if the same proxy object or
                // identical ID+endpoint is already active.
                if (
                    curActive &&
                    (curActive === resolvedProxy ||
                        (String(curActive.id || "") !== "" &&
                            String(curActive.id) === String(resolvedProxy.id || "") &&
                            curActive.ip === resolvedProxy.ip &&
                            curActive.port === resolvedProxy.port &&
                            curActive.type === resolvedProxy.type))
                ) {
                    return;
                }
                setActiveProxy(resolvedProxy);
            }
        };

        const processStatus = (data, genAtStart) => {
            if (statusGenerationRef && statusGenerationRef.current !== genAtStart) {
                return;
            }
            if (!data || typeof data !== "object") {
                throw new Error("invalid daemon status payload");
            }

            const {
                addLog: curAddLog,
                showAlertDialog: curShowAlert,
                dismissAlertDialog: curDismissAlert,
                t: curT,
            } = latestRef.current;

            statusErrorStreakRef.current = 0;
            if (daemonStatusRef.current !== "online") {
                setDaemonStatus("online");
            }

            const connected = !!data.isConnected;
            const establishing = !!data.isEstablishing;
            const sessionActive = connected || establishing;
            const proxyDead = !!data.isProxyDead;
            const killSwitchEmergency = !!data.killSwitchEmergency;

            setIsProxyDead((prev) => (prev === proxyDead ? prev : proxyDead));
            if (sessionActive && !proxyDead) {
                setFailedProxy((prev) => (prev === null ? prev : null));
            }

            if (!isSwitchingRef.current) {
                setIsConnecting((prev) => (prev === establishing ? prev : establishing));
            }

            const killSwitchTriggered =
                killSwitchEmergency && !isSwitchingRef.current;

            if (
                killSwitchTriggered &&
                !emergencyPopupShownRef.current &&
                !emergencyActionInFlightRef.current &&
                typeof curShowAlert === "function"
            ) {
                emergencyPopupShownRef.current = true;
                curShowAlert({
                    id: KILLSWITCH_DIALOG_ID,
                    title: curT("killswitchPopup.title"),
                    message: curT("killswitchPopup.message"),
                    variant: "danger",
                    confirmText: curT("killswitchPopup.confirm"),
                    onConfirmAction: async () => {
                        if (emergencyActionInFlightRef.current) return;
                        emergencyActionInFlightRef.current = true;
                        curAddLog(
                            "[KILL SWITCH] Подтверждено: отключаем сервер и снимаем блокировку фаервола.",
                            "warning",
                        );
                        try {
                            await wailsAPI.disconnect();
                        } catch (e) {
                            // best effort
                        }
                        try {
                            await wailsAPI.toggleKillSwitch(false);
                            setIsConnected(false);
                            setIsProxyDead(false);
                            setFailedProxy(null);
                            curAddLog(
                                "[KILL SWITCH] Сервер отключён, правила фаервола сняты. Настройка Kill Switch активна.",
                                "success",
                            );
                        } catch (e) {
                            curAddLog(
                                `[KILL SWITCH] Ошибка снятия блокировки: ${e?.message || e}`,
                                "error",
                            );
                        } finally {
                            emergencyActionInFlightRef.current = false;
                        }
                    },
                });
            }
            if ((sessionActive && !proxyDead) || !killSwitchEmergency) {
                if (emergencyPopupShownRef.current) {
                    emergencyPopupShownRef.current = false;
                    if (typeof curDismissAlert === "function") {
                        curDismissAlert(KILLSWITCH_DIALOG_ID);
                    }
                }
            }
            if (connected) {
                if (data.isProxyDead && !prevProxyDead.current) {
                    const nodeAddr = data.currentProxy?.subscriptionUrl
                        ? ""
                        : data.currentProxy?.ip || "";
                    curAddLog(
                        `Внимание: Узел ${nodeAddr} перестал отвечать! (Kill Switch: ${data.killSwitchActive})`,
                        "error",
                    );
                } else if (!data.isProxyDead && prevProxyDead.current) {
                    curAddLog(`Связь с узлом восстановлена.`, "success");
                }
            }
            prevProxyDead.current = !!data.isProxyDead;

            const allowStatus = !isSwitchingRef.current || establishing;
            if (allowStatus) {
                setIsConnected((prev) => (prev === connected ? prev : connected));
                if (!isSwitchingRef.current) resolveActiveProxy(data);
            }

            const nextUptime = typeof data.uptime === "number" ? data.uptime : 0;
            const nextDown = data.bytesReceived || 0;
            const nextUp = data.bytesSent || 0;
            const speedDown = data.speedReceived || 0;
            const speedUp = data.speedSent || 0;

            // When idle and already reset to zero, skip allocating new stats
            // and speedHistory objects every second.
            if (!connected && nextUptime === 0 && nextDown === 0 && nextUp === 0 && speedDown === 0 && speedUp === 0) {
                if (!wasIdleZeroRef.current) {
                    wasIdleZeroRef.current = true;
                    setUptime(0);
                    setStats({ download: 0, upload: 0 });
                    setSpeedHistory({
                        down: new Array(20).fill(0),
                        up: new Array(20).fill(0),
                    });
                }
                return;
            }
            wasIdleZeroRef.current = false;

            setUptime((prev) => (prev === nextUptime ? prev : nextUptime));
            setStats((prev) =>
                prev.download === nextDown && prev.upload === nextUp
                    ? prev
                    : { download: nextDown, upload: nextUp },
            );
            setSpeedHistory((h) => ({
                down: [...h.down.slice(1), speedDown],
                up: [...h.up.slice(1), speedUp],
            }));
        };

        let inFlight = false;
        let disposed = false;

        const fetchStatus = async (force = false) => {
            if (disposed || inFlight) return;
            if (!force && document.hidden) return;
            inFlight = true;
            const genAtStart = statusGenerationRef ? statusGenerationRef.current : 0;
            try {
                const data = await wailsAPI.getStatus();
                if (!disposed) {
                    processStatus(data, genAtStart);
                }
            } catch (error) {
                statusErrorStreakRef.current += 1;
                if (statusErrorStreakRef.current >= 3) {
                    setDaemonStatus("offline");
                    if (latestRef.current.isConnected) setIsConnected(false);
                }
            } finally {
                inFlight = false;
            }
        };

        const onStatusUpdate = (data) => {
            try {
                const genAtStart = statusGenerationRef
                    ? statusGenerationRef.current
                    : 0;
                processStatus(data, genAtStart);
            } catch (error) {
                console.error("status:update handler error:", error);
            }
        };

        const handleVisibility = () => {
            if (!document.hidden) {
                fetchStatus(true);
            }
        };

        EventsOn("status:update", onStatusUpdate);
        document.addEventListener("visibilitychange", handleVisibility);
        fetchStatus(true);
        const interval = setInterval(() => fetchStatus(false), 1000);
        return () => {
            disposed = true;
            clearInterval(interval);
            document.removeEventListener("visibilitychange", handleVisibility);
            EventsOff("status:update");
        };
    }, [
        setIsConnected,
        setIsConnecting,
        setActiveProxy,
        setFailedProxy,
        isSwitchingRef,
        statusGenerationRef,
    ]);

    return { isProxyDead, stats, speedHistory, daemonStatus, uptime };
};
