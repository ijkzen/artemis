import Foundation
import UIKit

/// Reports the iPhone/iPad hardware identifier as the model and UIKit's real
/// system version. Display-only; read once and cached by the Go bridge.
final class DeviceFactsPlugin: MyGoPlugin {
    func call(_ method: String, _ args: [String: Any], _ reply: @escaping PluginReply) {
        switch method {
        case "facts":
            let systemVersion = UIDevice.current.systemVersion
            let name = UIDevice.current.name
            // On iOS 16+ UIDevice.name collapses to the generic model ("iPhone")
            // without the special entitlement; don't echo that as a hostname.
            let deviceName = name == UIDevice.current.model ? "" : name
            reply(.success([
                "model": hardwareModel(),
                "osVersion": systemVersion,
                "deviceName": deviceName,
            ]))
        default:
            reply(.failure(PluginFailure("NoMethod", method)))
        }
    }

    private func hardwareModel() -> String {
        if let simulated = ProcessInfo.processInfo.environment["SIMULATOR_MODEL_IDENTIFIER"],
           !simulated.isEmpty {
            return simulated
        }
        var info = utsname()
        uname(&info)
        let machine = Mirror(reflecting: info.machine).children.reduce("") { acc, part in
            guard let byte = part.value as? Int8, byte != 0 else { return acc }
            return acc + String(UnicodeScalar(UInt8(byte)))
        }
        return machine.isEmpty ? UIDevice.current.model : machine
    }
}
