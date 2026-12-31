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

import React, { createContext, useContext, useState, useRef, useEffect, useCallback, useMemo } from "react";
import { isProxyListed } from "../utils/proxyPresence";
import { useConfigContext } from "./ConfigContext";
import { useLogActions } from "./LogContext";
import { useDaemonPing } from "../hooks/useDaemonPing";
import { useDaemonStatus } from "../hooks/useDaemonStatus";
import { useDaemonControl } from "../hooks/useDaemonControl";
import wailsAPI from "../utils/wailsAPI";

const ConnectionContext = createContext();
const TrafficContext = createContext();

/* Сколько кнопка питания не слушает нажатий, когда подключение при запуске
   появилось на экране и когда оно действительно началось. */
const STARTUP_CLICK_GUARD_MS = 1000;

export const ConnectionProvider = ({ children }) => {
    const {
        proxies,
        routingRules,
        settings,
        updateSetting,
        isConfigLoaded,
        showAlertDialog,
        dismissAlertDialog,
        isApplyingMode,
    } = useConfigContext();
    const { addLog } = useLogActions();

    const [isConnected, setIsConnected] = useState(false);
    const [isConnecting, setIsConnecting] = useState(false);
    const [isDisconnecting, setIsDisconnecting] = useState(false);
    const [failedProxy, setFailedProxy] = useState(null);
    const [activeProxy, setActiveProxy] = useState(null);

    const isSwitchingRef = useRef(false);
    // Monotonic counter incremented before every user-initiated control action.
    // The status poller captures it before each getStatus() call and discards
    // the response if the value changed during the await — this kills the race
    // where a stale poll overwrites isConnected right after a user action,
    // without needing arbitrary post-action lock timeouts.
    const statusGenerationRef = useRef(0);

    // Mirror mode-apply state into the connection flags so the UI shows
    // "reconnecting" instead of briefly flipping to "disconnected" while
    // the backend disconnect/connect cycle runs.
    useEffect(() => {
        if (isApplyingMode) {
            statusGenerationRef.current += 1;
            isSwitchingRef.current = true;
            setIsConnecting(true);
        } else {
            statusGenerationRef.current += 1;
            isSwitchingRef.current = false;
            setIsConnecting(false);
        }
    }, [isApplyingMode]);

    const {
        pings,
        refreshPings,
        isPinging,
        isManualPinging,
        pendingPingIds,
        isPingPending,
        isManualPingPending,
    } = useDaemonPing(proxies, isConfigLoaded);

    const { isProxyDead, stats, speedHistory, daemonStatus, uptime } = useDaemonStatus(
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
    );

    const { forgetActiveProxy, disconnectOnly, toggleConnection, selectAndConnect, deleteProxy, cancelConnect, isResolving } = useDaemonControl(
        isConnected,
        setIsConnected,
        setIsConnecting,
        setIsDisconnecting,
        activeProxy,
        setActiveProxy,
        failedProxy,
        setFailedProxy,
        proxies,
        routingRules,
        settings,
        updateSetting,
        daemonStatus,
        isSwitchingRef,
        addLog,
        showAlertDialog,
        pings,
        statusGenerationRef,
        /* Смену режима выбор сервера перехватывать не должен: её
           переподключение ведут настройки, а не этот хук. */
        isApplyingMode,
    );

    /* Сервер удалили вместе с подпиской или другим путём, а не кнопкой у
       самого сервера: главная не должна держать его ни подключённым, ни
       выбранным. До загрузки конфигурации список пуст — сверять рано. */
    const forgettingRef = useRef(false);
    useEffect(() => {
        if (!isConfigLoaded) return;
        if (failedProxy && !isProxyListed(proxies, failedProxy)) setFailedProxy(null);
        if (!activeProxy || forgettingRef.current || isProxyListed(proxies, activeProxy)) return;
        forgettingRef.current = true;
        forgetActiveProxy(isConnected || isConnecting).finally(() => {
            forgettingRef.current = false;
        });
    }, [isConfigLoaded, proxies, activeProxy, failedProxy, isConnected, isConnecting, forgetActiveProxy]);

    // A dead node in an AUTO group is a reason to move, not to stop — the group
    // still has other members. The dead node was just penalised in node stats,
    // so re-ranking demotes it on its own; no blacklist needed.
    //
    // The ref guards against a cascade: isProxyDead stays true across status
    // polls, and without it every poll would fire another reconnect.
    const autoFailoverInFlightRef = useRef(false);
    useEffect(() => {
        if (!isProxyDead) {
            autoFailoverInFlightRef.current = false;
            return;
        }
        if (activeProxy?.type?.toUpperCase() !== "AUTO") return;
        if (autoFailoverInFlightRef.current) return;
        // selectAndConnect's first act is to bail out when a switch is already
        // running. Arming the guard before that no-op would strand it set: the
        // call returns without throwing, so the catch below never clears it and
        // this dead-node episode would never fail over. Skip the round instead
        // and let a later render try again.
        if (isSwitchingRef.current) return;

        autoFailoverInFlightRef.current = true;
        (async () => {
            try {
                await selectAndConnect(activeProxy, true);
            } catch {
                autoFailoverInFlightRef.current = false;
            }
        })();
    }, [isProxyDead, activeProxy, selectAndConnect]);

    // Перезапуск с правами администратора просили ради подключения — новый
    // экземпляр доводит его сам. Go отдаёт сервер один раз и только после
    // уборки хвостов прошлой сессии, поэтому после await читаем свежее
    // состояние через ref.
    const resumeTakenRef = useRef(false);
    const resumeStateRef = useRef({});
    resumeStateRef.current = { proxies, isConnected, selectAndConnect, disconnectOnly };

    /*
     * Подключение при запуске ждёт уборки хвостов и сети, и кнопка на это
     * время выглядела свободной — её нажимали по привычке. Ожидание видно
     * сразу как запуск; нажатие в первую секунду после его появления и в
     * первую секунду настоящего запуска пропускается, а позже, пока
     * подключение ещё ждёт, отменяет его.
     */
    const [startupPending, setStartupPending] = useState(false);
    const startupPendingRef = useRef(false);
    const startupCancelledRef = useRef(false);
    const startupGuardUntilRef = useRef(0);
    const markStartupPending = (pending) => {
        startupPendingRef.current = pending;
        setStartupPending(pending);
    };

    useEffect(() => {
        if (isConnecting && startupPendingRef.current) {
            markStartupPending(false);
        }
    }, [isConnecting]);

    useEffect(() => {
        if (!isConfigLoaded || resumeTakenRef.current) return;
        resumeTakenRef.current = true;
        (async () => {
            if (await wailsAPI.hasPendingConnect()) {
                startupGuardUntilRef.current = Date.now() + STARTUP_CLICK_GUARD_MS;
                markStartupPending(true);
            }
            const id = await wailsAPI.takePendingConnect();
            const wasPending = startupPendingRef.current;
            if (!id || startupCancelledRef.current) {
                markStartupPending(false);
                return;
            }
            const { proxies: list, isConnected: connected, selectAndConnect: connect } =
                resumeStateRef.current;
            if (connected || isSwitchingRef.current) {
                markStartupPending(false);
                return;
            }
            const proxy = list.find((p) => String(p.id) === String(id));
            if (!proxy) {
                markStartupPending(false);
                addLog("Сервер для подключения при запуске не найден.", "warning");
                return;
            }
            if (wasPending) {
                startupGuardUntilRef.current = Date.now() + STARTUP_CLICK_GUARD_MS;
            }
            // Держим startupPending до тех пор, пока selectAndConnect сам не
            // переведёт экран в isConnecting (или не завершится на отказе прав),
            // чтобы при холодном подборе релейной пары кнопка не проваливалась
            // в idle на секунду между takePendingConnect и setIsConnecting.
            try {
                await connect(proxy);
            } finally {
                markStartupPending(false);
            }
            if (await wailsAPI.verifyTunnelTraffic()) return;
            addLog("Страховка автоподключения: трафик не идёт — переподключение.", "warning");
            await resumeStateRef.current.disconnectOnly();
            await resumeStateRef.current.selectAndConnect(proxy);
        })();
    }, [isConfigLoaded, addLog]);

    const guardStartupClick = useCallback(
        (action) =>
            (...args) => {
                if (Date.now() < startupGuardUntilRef.current) return undefined;
                if (startupPendingRef.current) {
                    startupCancelledRef.current = true;
                    markStartupPending(false);
                    addLog("Подключение при запуске отменено.", "info");
                    return undefined;
                }
                return action(...args);
            },
        [addLog],
    );
    const guardedToggleConnection = useCallback(
        (...args) => guardStartupClick(toggleConnection)(...args),
        [guardStartupClick, toggleConnection],
    );
    const guardedCancelConnect = useCallback(
        (...args) => guardStartupClick(cancelConnect)(...args),
        [guardStartupClick, cancelConnect],
    );

    const effectiveIsConnecting = isConnecting || startupPending;

    const value = useMemo(
        () => ({
            isConnected,
            isConnecting: effectiveIsConnecting,
            isResolving,
            isDisconnecting,
            isProxyDead,
            failedProxy,
            setFailedProxy,
            activeProxy,
            setActiveProxy,
            pings,
            refreshPings,
            isPinging,
            isManualPinging,
            pendingPingIds,
            isPingPending,
            isManualPingPending,
            daemonStatus,
            disconnectOnly,
            toggleConnection: guardedToggleConnection,
            selectAndConnect,
            deleteProxy,
            cancelConnect: guardedCancelConnect,
        }),
        [
            isConnected,
            effectiveIsConnecting,
            isResolving,
            isDisconnecting,
            isProxyDead,
            failedProxy,
            activeProxy,
            pings,
            refreshPings,
            isPinging,
            isManualPinging,
            pendingPingIds,
            isPingPending,
            isManualPingPending,
            daemonStatus,
            disconnectOnly,
            guardedToggleConnection,
            selectAndConnect,
            deleteProxy,
            guardedCancelConnect,
        ],
    );

    const trafficValue = useMemo(
        () => ({ stats, speedHistory, uptime }),
        [stats, speedHistory, uptime],
    );

    return (
        <ConnectionContext.Provider value={value}>
            <TrafficContext.Provider value={trafficValue}>
                {children}
            </TrafficContext.Provider>
        </ConnectionContext.Provider>
    );
};

export const useConnectionContext = () => {
    const context = useContext(ConnectionContext);
    if (!context)
        throw new Error(
            "useConnectionContext must be used within ConnectionProvider",
        );
    return context;
};

export const useTrafficContext = () => {
    const context = useContext(TrafficContext);
    if (!context)
        throw new Error(
            "useTrafficContext must be used within ConnectionProvider",
        );
    return context;
};
