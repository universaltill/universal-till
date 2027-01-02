package cloudsync

// TypeConnectFiscalProvider connects the cash box the owner picked in my.:
// {provider, environment, cashbox_id}. There is no key in it: the main till
// asks the cloud for it, sealed to itself, exactly as after a tap on the till.
// The cloud sends it to one till. Another till does not leave it waiting: its
// handler answers not_main_till.
const TypeConnectFiscalProvider = "connect_fiscal_provider"
