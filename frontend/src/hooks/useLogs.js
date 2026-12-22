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

import { useState, useEffect, useCallback, useRef } from "react";
import { EventsOn, EventsOff } from "../../wailsjs/runtime/runtime";
import wailsAPI from "../utils/wailsAPI";

const MAX_BACKEND_LOGS = 500;
const LOG_FLUSH_INTERVAL_MS = 150;
const VISIBILITY_SYNC_COOLDOWN_MS = 1000;

export const useLogs = () => {
    const [logs, setLogs] = useState([
        {
            timestamp: Date.now(),
            time: new Date().toLocaleTimeString(),
            msg: "Интерфейс запущен. Подключение к фоновой службе...",
            type: "info",
        },
    ]);
    const [backendLogs, setBackendLogs] = useState([]);

    const pendingRef = useRef([]);
    const flushTimerRef = useRef(null);
    const lastSyncRef = useRef(0);

    const addLog = useCallback((msg, type = "info") => {
        setLogs((prev) =>
            [
                {
                    timestamp: Date.now(),
                    time: new Date().toLocaleTimeString(),
                    msg,
                    type,
                },
                ...prev,
            ].slice(0, 50),
        );
    }, []);

    useEffect(() => {
        let cancelled = false;

        const fetchRecentLogs = async (force = false) => {
            const now = Date.now();
            if (!force && now - lastSyncRef.current < VISIBILITY_SYNC_COOLDOWN_MS) {
                return;
            }
            lastSyncRef.current = now;
            try {
                const recentLogs = await wailsAPI.getLogs(1, 200);
                if (!cancelled && recentLogs && recentLogs.items) {
                    pendingRef.current = [];
                    setBackendLogs(recentLogs.items);
                }
            } catch (err) {
                console.error("Failed to fetch initial logs:", err);
            }
        };
        fetchRecentLogs(true);

        const flushPending = () => {
            flushTimerRef.current = null;
            if (cancelled || pendingRef.current.length === 0) return;
            const batch = pendingRef.current;
            pendingRef.current = [];
            // Newest entries come last in `batch`; reverse so newest is at index 0.
            batch.reverse();
            setBackendLogs((prevLogs) => {
                if (batch.length >= MAX_BACKEND_LOGS) {
                    return batch.slice(0, MAX_BACKEND_LOGS);
                }
                return [...batch, ...prevLogs].slice(0, MAX_BACKEND_LOGS);
            });
        };

        EventsOn("log", (logEntry) => {
            if (!logEntry) return;
            pendingRef.current.push(logEntry);
            if (pendingRef.current.length > MAX_BACKEND_LOGS) {
                pendingRef.current = pendingRef.current.slice(-MAX_BACKEND_LOGS);
            }
            if (flushTimerRef.current === null) {
                flushTimerRef.current = window.setTimeout(
                    flushPending,
                    LOG_FLUSH_INTERVAL_MS,
                );
            }
        });

        const handleVisible = () => {
            if (!document.hidden) {
                fetchRecentLogs(false);
            }
        };
        document.addEventListener("visibilitychange", handleVisible);
        window.addEventListener("focus", handleVisible);

        return () => {
            cancelled = true;
            if (flushTimerRef.current !== null) {
                window.clearTimeout(flushTimerRef.current);
                flushTimerRef.current = null;
            }
            document.removeEventListener("visibilitychange", handleVisible);
            window.removeEventListener("focus", handleVisible);
            EventsOff("log");
        };
    }, []);

    const clearLogs = useCallback(() => {
        pendingRef.current = [];
        setLogs([]);
        setBackendLogs([]);
    }, []);

    return { logs, backendLogs, addLog, clearLogs };
};
