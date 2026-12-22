import { BasePlugin } from '@appium/base-plugin';
import { logger } from '@appium/support';
import { loadConfig } from './src/config/loader.js';
import { createApiClient, GadsApiClient } from './src/api/client.js';

// Plugin constants
const NAME = 'GADS';
const log = logger.getLogger(NAME); // Appium-support logger, namespaced to "GADS"

/**
 * GadsAppium
 *
 * Custom Appium plugin that:
 *  - Registers the Appium server instance with an external "GADS" hub
 *  - Mirrors all server logs to that hub, tagged by session
 */
class GadsAppium extends BasePlugin {
    static apiClient = null;
    // Static property to hold the current Appium session ID
    static currentSessionId = "";
    // Timestamp of the last throttled command-activity report to the provider
    static lastCommandReportTs = 0;

    /**
     * updateServer
     *
     * Called once when Appium server starts up.
     * Registers the server with the hub, and configures log forwarding.
     *
     * @param {object} _app         placeholder for the Express app
     * @param {object} httpServer   The HTTP server
     * @param {object} cliArgs      Parsed CLI arguments
   */
    static async updateServer(_app, httpServer, cliArgs) {
        // Load config from --plugin-gads-config, which Appium's CLI parser exposes
        // as the nested plugin.gads.config; the flat camelCase key is kept as a
        // fallback for safety
        const cfg = loadConfig(
            cliArgs.plugin?.gads?.config ?? cliArgs.pluginGadsConfig
        )

        // Create API client
        const axiosInstance = createApiClient(cfg)
        GadsAppium.apiClient = new GadsApiClient(axiosInstance)

        // Save config globally
        GadsAppium.cfg = cfg

        // Attempt to register this Appium instance with the GADS hub
        try {
            await GadsAppium.apiClient.register(cfg);
            log.info(`Registering device at -> ${cfg.providerUrl}/register`)
        } catch (e) {
            log.warn(`Device registration failed: ${e.message}`)
        }

        // Hook into npm‐log (the global logger Appium uses) to forward logs
        const npmlog = /** @type {import('npmlog')} */ (global._global_npmlog)
        npmlog.disableColor()

        // On server start setup a sequence number for proper ordering of logs
        // Because its possible that Appium sends multiple logs with the same timestamp
        let logSeq = 0

        // For each log event, POST to GADS provider /log endpoint (fire-and-forget)
        npmlog.on('log', ({ level, message, prefix }) => {
            // Increment the sequence number to ensure ordering of the logs when presented by GADS from the db
            const seq = logSeq++

            GadsAppium.apiClient.sendLog({
                level: level,
                message: message,
                session_id: GadsAppium.currentSessionId,
                prefix: prefix,
                timestamp: Date.now(),
                sequenceNumber: seq
            })
        })
        log.info(`Mirroring logs to -> ${cfg.providerUrl}/logs`)

        // Observe requests instead of using a generic handle(), which disables direct
        // proxying and breaks proxy-based drivers such as appium-tizen-tv-driver
        httpServer.on('request', (req) => GadsAppium.reportCommandActivity(req))

        setInterval(() => {
            GadsAppium.apiClient.sendPing({
                timestamp: Date.now(),
                session_id: GadsAppium.currentSessionId
            });
        }, cfg.heartbeatIntervalMs)
    }

    /**
     * createSession
     *
     * Wraps session creation to capture the generated sessionId and notify the provider.
     * That sessionId is used to tag subsequent log messages. The resolved session
     * capabilities are sent along so GADS knows what the driver actually started with.
     *
     * Calls through via next() (canonical plugin chaining) - the capability arguments
     * differ between Appium 2 and 3, but the result shape {value: [sessionId, caps,
     * protocol]} is identical across both majors.
     *
     * @param {Function} next   The next handler in the chain
     * @param {object} driver   The underlying driver instance
     * @param {...object} capabilities  The session capabilities arguments (W3C ones are checked for locked capabilities)
     * @returns {object}        The session creation result
   */
    async createSession(next, driver, ...capabilities) {
        // Make sure instance has access to the loaded config
        this.cfg = GadsAppium.cfg

        // Appium parses the arguments after this handler, so changes reach the driver
        const locked = GadsAppium.cfg?.lockedCapabilities
        if (locked) {
            const overridden = new Set()
            for (const caps of capabilities) {
                enforceLockedCapabilities(caps, locked).forEach((name) => overridden.add(name))
            }
            if (overridden.size) {
                log.warn(`GADS removed client override of locked capabilities [${[...overridden]}] udid=${GadsAppium.cfg?.udid}`)
            }
        }

        const createSessionResult = await next()

        // Extract the sessionId and the resolved capabilities
        const sessionId = createSessionResult?.value?.[0]
        if (sessionId) {
            this.sessionId = sessionId;
            GadsAppium.currentSessionId = sessionId;
            try {
                await GadsAppium.apiClient.addSession(sessionId, createSessionResult?.value?.[1])
            } catch (error) {
                // Creation already succeeded in Appium. Do not orphan that driver
                // when provider registration fails and the client receives an error.
                log.debug(`GADS cleanup after registration failure udid=${this.cfg?.udid} session=${sessionId}`)
                try {
                    await driver.deleteSession(sessionId)
                    await GadsAppium.apiClient.removeSession(sessionId)
                } catch {
                    log.debug(`GADS rollback incomplete udid=${this.cfg?.udid} session=${sessionId}`)
                } finally {
                    if (GadsAppium.currentSessionId === sessionId) GadsAppium.currentSessionId = ''
                }
                throw error
            }
        }

        return createSessionResult
    }

    /**
     * deleteSession
     *
     * Wraps driver.deleteSession to clear the stored sessionId when the session ends and notify the provider
     *
     * @param {Function} next       The next handler in the chain
     * @param {object} driver       The underlying driver instance
     * @param {string} sessionId    The sessionId to delete
   */
    async deleteSession(next, driver, sessionId) {
        log.debug(`GADS cleanup start udid=${GadsAppium.cfg?.udid} session=${sessionId}`)
        const result = await next()
        if (GadsAppium.currentSessionId === sessionId) {
            GadsAppium.currentSessionId = ''
        }
        try {
            await GadsAppium.apiClient.removeSession(sessionId)
        } catch {
            log.debug(`GADS cleanup notification failed udid=${GadsAppium.cfg?.udid} session=${sessionId}`)
        }
        log.debug(`GADS cleanup complete udid=${GadsAppium.cfg?.udid} session=${sessionId}`)
        return result
    }

    /**
     * Reports session command activity to the provider, at most once per 2 seconds
     * @param {object} req   The incoming HTTP request
   */
    static reportCommandActivity(req) {
        const commandMatch = /\/session\/([^/]+)(\/.*)?$/.exec(req.url?.split('?')[0] ?? '')
        // deleteSession is handled by its own plugin method, as createSession is
        if (!commandMatch || (req.method === 'DELETE' && !commandMatch[2])) {
            return
        }
        const now = Date.now()
        if (now - GadsAppium.lastCommandReportTs > 2000) {
            GadsAppium.lastCommandReportTs = now
            GadsAppium.apiClient.sendCommand({
                command: `${req.method} ${commandMatch[2] ?? '/'}`,
                session_id: commandMatch[1],
                timestamp: now,
            })
        }
    }

    /**
     * onUnexpectedShutdown
     *
     * Wraps onUnexpectedShutdown which detects that the session's driver crashed (e.g., emulator dies, app quits abruptly) etc and notifies the provider
     *
     * @param {object} driver   Тhe underlying driver instance
     * @param {string} cause    The cause of the shutdown
   */
    async onUnexpectedShutdown(driver, cause) {
        const sessionId = this.sessionId || driver.sessionId
        log.debug(`GADS unexpected shutdown udid=${GadsAppium.cfg?.udid} session=${sessionId}`)
        if (GadsAppium.currentSessionId === sessionId) GadsAppium.currentSessionId = ''
        if (sessionId) {
            try {
                await GadsAppium.apiClient.removeSession(sessionId)
            } catch {
                log.debug(`GADS shutdown notification failed session=${sessionId}`)
            }
        }
    }

    /**x
     * metadata
     *
     * Describes the plugin for Appium’s `--use-plugins` flag.
   */
    static get metadata() {
        return { pluginName: NAME };
    }
}

/**
 * Sets each locked capability in alwaysMatch of a W3C capabilities object and removes the client's
 * own value of it from alwaysMatch, every firstMatch entry and their appium:options (there with or
 * without the appium: prefix) - Appium would otherwise prefer the client's value over the server default.
 *
 * @param {object} caps     W3C capabilities ({alwaysMatch, firstMatch}), changed in place
 * @param {object} locked   Locked capability names (with the appium: prefix) and their values
 * @returns {string[]}      Names of locked capabilities the client sent with another value
 */
function enforceLockedCapabilities(caps, locked) {
    if (!caps || typeof caps !== 'object' || !('alwaysMatch' in caps || 'firstMatch' in caps)) {
        return []
    }
    const overridden = new Set()
    const strip = (entry, inOptions = false) => {
        if (!entry || typeof entry !== 'object') {
            return
        }
        const options = entry['appium:options']
        if (!inOptions && options && typeof options === 'object' && Object.keys(options).length) {
            strip(options, true)
            // An emptied appium:options in both alwaysMatch and firstMatch fails the capabilities merge
            if (!Object.keys(options).length) delete entry['appium:options']
        }
        for (const [name, value] of Object.entries(locked)) {
            for (const key of inOptions ? [name, name.replace(/^appium:/, '')] : [name]) {
                if (key in entry) {
                    if (entry[key] !== value) overridden.add(name.replace(/^appium:/, ''))
                    delete entry[key]
                }
            }
        }
    }
    if (caps.alwaysMatch === undefined) {
        caps.alwaysMatch = {}
    } else if (!caps.alwaysMatch || typeof caps.alwaysMatch !== 'object' || Array.isArray(caps.alwaysMatch)) {
        return [] // invalid W3C capabilities, Appium rejects them
    }
    strip(caps.alwaysMatch)
    for (const entry of Array.isArray(caps.firstMatch) ? caps.firstMatch : []) {
        strip(entry)
    }
    Object.assign(caps.alwaysMatch, locked)
    return [...overridden]
}

export { GadsAppium };